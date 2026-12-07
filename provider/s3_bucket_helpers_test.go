package provider

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestS3BucketName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		tenant string
		bucket string
		want   string
	}{
		{"", "mybucket", "mybucket"},
		{"t1", "mybucket", "t1:mybucket"},
		{"t1", "t1:mybucket", "t1:mybucket"},
	}

	for _, tc := range tests {
		if got := s3BucketName(tc.tenant, tc.bucket); got != tc.want {
			t.Errorf("s3BucketName(%q, %q) = %q, want %q", tc.tenant, tc.bucket, got, tc.want)
		}
	}
}

func TestParseBucketImportID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id         string
		wantTenant string
		wantBucket string
	}{
		{"mybucket", "", "mybucket"},
		{"mytenant/mybucket", "mytenant", "mybucket"},
		{"mytenant:mybucket", "mytenant", "mybucket"},
		{"/mybucket", "", "/mybucket"},
		{"mytenant/", "", "mytenant/"},
		{":mybucket", "", ":mybucket"},
		{"mytenant:", "", "mytenant:"},
	}

	for _, tc := range tests {
		gotTenant, gotBucket := parseBucketImportID(tc.id)
		if gotTenant != tc.wantTenant || gotBucket != tc.wantBucket {
			t.Errorf("parseBucketImportID(%q) = (%q, %q), want (%q, %q)", tc.id, gotTenant, gotBucket, tc.wantTenant, tc.wantBucket)
		}
	}
}

func newMockS3Client(t *testing.T, handler http.HandlerFunc) *s3.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider("ak", "sk", ""),
		HTTPClient:   srv.Client(),
	})
}

func TestEmptyAndDeleteBucketViaS3_ChunksOver1000Objects(t *testing.T) {
	t.Parallel()

	type deleteReqXML struct {
		Objects []struct {
			Key       string `xml:"Key"`
			VersionId string `xml:"VersionId"`
		} `xml:"Object"`
	}

	var mu sync.Mutex
	var batchSizes []int
	deletedBucket := false

	s3c := newMockS3Client(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Has("versions"):
			// Return 1000 versions + 250 delete markers = 1250 items in one page.
			var b strings.Builder
			b.WriteString(`<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>big-bucket</Name><IsTruncated>false</IsTruncated>`)
			for i := 0; i < 1000; i++ {
				fmt.Fprintf(&b, `<Version><Key>k-%d</Key><VersionId>v-%d</VersionId></Version>`, i, i)
			}
			for i := 0; i < 250; i++ {
				fmt.Fprintf(&b, `<DeleteMarker><Key>m-%d</Key><VersionId>dm-%d</VersionId></DeleteMarker>`, i, i)
			}
			b.WriteString(`</ListVersionsResult>`)
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(b.String()))

		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read delete body: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			var req deleteReqXML
			if err := xml.Unmarshal(body, &req); err != nil {
				t.Errorf("unmarshal delete body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if len(req.Objects) > maxS3DeleteObjectsBatch {
				t.Errorf("DeleteObjects batch size %d exceeds %d", len(req.Objects), maxS3DeleteObjectsBatch)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			batchSizes = append(batchSizes, len(req.Objects))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`))

		case r.Method == http.MethodDelete:
			mu.Lock()
			deletedBucket = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	})

	if err := emptyAndDeleteBucketViaS3(context.Background(), s3c, "big-bucket"); err != nil {
		t.Fatalf("emptyAndDeleteBucketViaS3 failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(batchSizes) != 2 || batchSizes[0] != 1000 || batchSizes[1] != 250 {
		t.Fatalf("batchSizes = %v, want [1000 250]", batchSizes)
	}
	if !deletedBucket {
		t.Fatal("expected DeleteBucket to be called after emptying batches")
	}
}

func TestEmptyAndDeleteBucketViaS3_SurfacesDeleteObjectsErrors(t *testing.T) {
	t.Parallel()

	deletedBucket := false
	s3c := newMockS3Client(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Has("versions"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`
<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>locked-bucket</Name>
  <IsTruncated>false</IsTruncated>
  <Version><Key>locked.txt</Key><VersionId>v1</VersionId></Version>
</ListVersionsResult>`))

		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`
<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Error>
    <Key>locked.txt</Key>
    <VersionId>v1</VersionId>
    <Code>AccessDenied</Code>
    <Message>Object is locked</Message>
  </Error>
</DeleteResult>`))

		case r.Method == http.MethodDelete:
			deletedBucket = true
			w.WriteHeader(http.StatusNoContent)

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	})

	err := emptyAndDeleteBucketViaS3(context.Background(), s3c, "locked-bucket")
	if err == nil {
		t.Fatal("expected error from DeleteObjects partial failure, got nil")
	}
	if !strings.Contains(err.Error(), "locked.txt") || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("error = %q, want mention of locked.txt and AccessDenied", err.Error())
	}
	if deletedBucket {
		t.Fatal("DeleteBucket must not be called when DeleteObjects reported errors")
	}
}

func TestEmptyAndDeleteBucketViaS3_EmptyBucket(t *testing.T) {
	t.Parallel()

	deleteObjectsCalled := false
	deleteBucketCalled := false

	s3c := newMockS3Client(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Has("versions"):
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<ListVersionsResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>empty-bucket</Name><IsTruncated>false</IsTruncated></ListVersionsResult>`))
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			deleteObjectsCalled = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete:
			deleteBucketCalled = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	})

	if err := emptyAndDeleteBucketViaS3(context.Background(), s3c, "empty-bucket"); err != nil {
		t.Fatalf("emptyAndDeleteBucketViaS3 failed: %v", err)
	}
	if deleteObjectsCalled {
		t.Fatal("DeleteObjects should not be called for an empty bucket")
	}
	if !deleteBucketCalled {
		t.Fatal("expected DeleteBucket to be called")
	}
}
