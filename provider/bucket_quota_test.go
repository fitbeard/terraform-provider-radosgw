package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestSetAccountBucketQuota(t *testing.T) {
	t.Parallel()

	var got *http.Request
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	enabled, maxSize := true, int64(1024)
	existingObjects := int64(50)
	existing := admin.QuotaSpec{MaxObjects: &existingObjects}
	err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b", Enabled: &enabled, MaxSize: &maxSize}, existing)
	if err != nil {
		t.Fatal(err)
	}

	if got.Method != http.MethodPut || got.URL.Path != "/admin/bucket" {
		t.Fatalf("got %s %s", got.Method, got.URL.Path)
	}
	if ct := got.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	// RGW needs uid present and empty so it skips user lookup, and a JSON body
	// so RGWBucket::init handles both bare and tenant/bucket names.
	want := url.Values{"quota": {""}, "uid": {""}, "bucket": {"b"}}
	if q := got.URL.Query().Encode(); q != want.Encode() {
		t.Fatalf("query = %s, want %s", q, want.Encode())
	}

	var parsed struct {
		Enabled    bool  `json:"enabled"`
		CheckOnRaw bool  `json:"check_on_raw"`
		MaxSize    int64 `json:"max_size"`
		MaxObjects int64 `json:"max_objects"`
	}
	if err := json.Unmarshal(gotBody, &parsed); err != nil {
		t.Fatalf("unmarshal body %q: %v", string(gotBody), err)
	}
	if !parsed.Enabled || parsed.MaxSize != 1024 || parsed.MaxObjects != 50 {
		t.Fatalf("parsed body = %+v, want enabled=true max_size=1024 max_objects=50", parsed)
	}

	// RGW verifies admin ops against UNSIGNED-PAYLOAD (without x-amz-content-sha256).
	signedAt, err := time.Parse("20060102T150405Z", got.Header.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	if h := got.Header.Get("X-Amz-Content-Sha256"); h != "" {
		t.Fatalf("expected no X-Amz-Content-Sha256 header, got %q", h)
	}
	expected, _ := http.NewRequest(http.MethodPut, srv.URL+got.URL.RequestURI(), bytes.NewReader(gotBody))
	expected.Header.Set("Content-Type", "application/json")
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
	if err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b"}, admin.QuotaSpec{}); err != nil {
		t.Fatal(err)
	}
	if path != "/admin/bucket" {
		t.Fatalf("path = %s, want /admin/bucket", path)
	}
}

func TestSetAccountBucketQuotaErrorStatus(t *testing.T) {
	t.Parallel()

	t.Run("not_found", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("<Error><Code>NoSuchBucket</Code></Error>"))
		}))
		defer srv.Close()

		c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
		err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b"}, admin.QuotaSpec{})
		if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "NoSuchBucket") {
			t.Fatalf("err = %v, want 404 with NoSuchBucket", err)
		}
	})

	t.Run("server_error_wraps_internal_error", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"Code":"UnknownError"}`))
		}))
		defer srv.Close()

		c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
		err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "b"}, admin.QuotaSpec{})
		if !errors.Is(err, admin.ErrInternalError) {
			t.Fatalf("err = %v, want errors.Is(_, admin.ErrInternalError)", err)
		}
	})
}

func TestSetAccountBucketQuotaTenantBucket(t *testing.T) {
	t.Parallel()

	var query url.Values
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		gotBody, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()

	c := &RadosgwClient{Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", HTTPClient: srv.Client()}
	enabled, maxSize := true, int64(2048)
	if err := setAccountBucketQuota(context.Background(), c, admin.QuotaSpec{Bucket: "t/b", Enabled: &enabled, MaxSize: &maxSize}, admin.QuotaSpec{}); err != nil {
		t.Fatal(err)
	}
	// JSON body causes RGW to skip query-param pre-load and let RGWBucket::init
	// split "t/b" while skipping user lookup for empty uid.
	if uid, bucket := query.Get("uid"), query.Get("bucket"); uid != "" || bucket != "t/b" {
		t.Fatalf("uid = %q, bucket = %q, want \"\", \"t/b\"", uid, bucket)
	}
	if len(gotBody) == 0 {
		t.Fatal("expected non-empty JSON body")
	}
}

func TestBuildIndividualBucketQuotaSpec(t *testing.T) {
	t.Parallel()

	quota := BucketQuotaModel{
		Enabled:    types.BoolValue(true),
		MaxSize:    types.Int64Value(1048576),
		MaxObjects: types.Int64Value(42),
	}

	cases := []struct {
		name        string
		adminBucket string
		info        admin.Bucket
		wantUID     string
		wantBucket  string
		wantIsAcct  bool
	}{
		{
			name:        "untenanted_standalone_user",
			adminBucket: "mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Owner: "alice"},
			wantUID:     "alice",
			wantBucket:  "mybucket",
			wantIsAcct:  false,
		},
		{
			name:        "tenanted_standalone_user_qualified_owner",
			adminBucket: "tenant1/mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Tenant: "tenant1", Owner: "tenant1$alice"},
			wantUID:     "tenant1$alice",
			wantBucket:  "mybucket",
			wantIsAcct:  false,
		},
		{
			name:        "tenanted_standalone_user_unqualified_owner",
			adminBucket: "tenant1/mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Tenant: "tenant1", Owner: "alice"},
			wantUID:     "tenant1$alice",
			wantBucket:  "mybucket",
			wantIsAcct:  false,
		},
		{
			name:        "untenanted_account_owner",
			adminBucket: "mybucket",
			info:        admin.Bucket{Bucket: "mybucket", Owner: "RGW01407388181727410"},
			wantUID:     "RGW01407388181727410",
			wantBucket:  "mybucket",
			wantIsAcct:  true,
		},
		{
			name:        "tenanted_account_owner",
			adminBucket: "testacct0/testbucket0",
			info:        admin.Bucket{Bucket: "testbucket0", Tenant: "testacct0", Owner: "RGW01407388181727410"},
			wantUID:     "RGW01407388181727410",
			wantBucket:  "testacct0/testbucket0",
			wantIsAcct:  true,
		},
		{
			name:        "tenanted_account_owner_tenant_from_bucket_info",
			adminBucket: "testbucket0",
			info:        admin.Bucket{Bucket: "testbucket0", Tenant: "testacct0", Owner: "RGW01407388181727410"},
			wantUID:     "RGW01407388181727410",
			wantBucket:  "testacct0/testbucket0",
			wantIsAcct:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec, isAcct := buildIndividualBucketQuotaSpec(tc.adminBucket, tc.info, quota)
			if isAcct != tc.wantIsAcct {
				t.Fatalf("isAccountOwned = %v, want %v", isAcct, tc.wantIsAcct)
			}
			if spec.UID != tc.wantUID {
				t.Fatalf("UID = %q, want %q", spec.UID, tc.wantUID)
			}
			if spec.Bucket != tc.wantBucket {
				t.Fatalf("Bucket = %q, want %q", spec.Bucket, tc.wantBucket)
			}
			if spec.Enabled == nil || !*spec.Enabled {
				t.Fatalf("Enabled = %v, want true", spec.Enabled)
			}
			if spec.MaxSize == nil || *spec.MaxSize != 1048576 {
				t.Fatalf("MaxSize = %v, want 1048576", spec.MaxSize)
			}
			if spec.MaxObjects == nil || *spec.MaxObjects != 42 {
				t.Fatalf("MaxObjects = %v, want 42", spec.MaxObjects)
			}
		})
	}
}
