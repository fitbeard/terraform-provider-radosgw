package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/ceph/go-ceph/rgw/admin"
)

func TestSetAccountBucketQuota(t *testing.T) {
	t.Parallel()

	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	enabled, maxSize := true, int64(1024)
	err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b", Enabled: &enabled, MaxSize: &maxSize})
	if err != nil {
		t.Fatal(err)
	}

	if got.Method != http.MethodPut || got.URL.Path != "/admin/bucket" {
		t.Fatalf("got %s %s", got.Method, got.URL.Path)
	}
	// RGW needs uid present but empty, so it skips the user lookup.
	want := url.Values{"quota": {""}, "uid": {""}, "bucket": {"b"}, "enabled": {"true"}, "max-size": {"1024"}}
	if q := got.URL.Query().Encode(); q != want.Encode() {
		t.Fatalf("query = %s, want %s", q, want.Encode())
	}

	// RGW verifies admin ops against UNSIGNED-PAYLOAD. Any other hash fails with SignatureDoesNotMatch.
	signedAt, err := time.Parse("20060102T150405Z", got.Header.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	expected, _ := http.NewRequest(http.MethodPut, srv.URL+got.URL.RequestURI(), nil)
	creds := aws.Credentials{AccessKeyID: "ak", SecretAccessKey: "sk"}
	if err := v4.NewSigner().SignHTTP(context.Background(), creds, expected, "UNSIGNED-PAYLOAD", "s3", "default", signedAt); err != nil {
		t.Fatal(err)
	}
	if a, b := got.Header.Get("Authorization"), expected.Header.Get("Authorization"); a != b {
		t.Fatalf("Authorization = %s, want %s", a, b)
	}
}

func TestSetAccountBucketQuotaTrailingSlashEndpoint(t *testing.T) {
	t.Parallel()

	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL + "/", AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	if err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b"}); err != nil {
		t.Fatal(err)
	}
	if path != "/admin/bucket" {
		t.Fatalf("path = %s, want /admin/bucket", path)
	}
}

func TestSetAccountBucketQuotaErrorStatus(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<Error><Code>NoSuchBucket</Code></Error>"))
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b"})
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Fatalf("err = %v, want 404 with NoSuchBucket", err)
	}
}

func TestSetAccountBucketQuotaTenantBucket(t *testing.T) {
	t.Parallel()

	var query url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	if err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "t/b"}); err != nil {
		t.Fatal(err)
	}
	// RGW resolves the bucket's tenant from the uid, not the bucket name.
	if uid, bucket := query.Get("uid"), query.Get("bucket"); uid != "t$" || bucket != "b" {
		t.Fatalf("uid = %q, bucket = %q, want \"t$\", \"b\"", uid, bucket)
	}
}
