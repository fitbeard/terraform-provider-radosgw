package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/smithy-go"
	"github.com/ceph/go-ceph/rgw/admin"
)

func TestJitteredDelay(t *testing.T) {
	t.Parallel()

	if got := jitteredDelay(0); got != 0 {
		t.Fatalf("jitteredDelay(0) = %v, want 0", got)
	}
	if got := jitteredDelay(-time.Second); got != 0 {
		t.Fatalf("jitteredDelay(-1s) = %v, want 0", got)
	}
	if got := jitteredDelay(time.Nanosecond); got != time.Nanosecond {
		t.Fatalf("jitteredDelay(1ns) = %v, want 1ns", got)
	}

	d := 100 * time.Millisecond
	for i := 0; i < 50; i++ {
		got := jitteredDelay(d)
		if got < d/2 || got >= d {
			t.Fatalf("jitteredDelay(%v) = %v, want in [%v, %v)", d, got, d/2, d)
		}
	}
}

func TestRetryWithBackoff(t *testing.T) {
	t.Parallel()

	fastPolicy := retryPolicy{initialDelay: 2 * time.Millisecond, maxDelay: 10 * time.Millisecond}
	retryableErr := &IAMError{Code: "DeleteConflict", StatusCode: http.StatusConflict}
	permanentErr := &IAMError{Code: "AccessDenied", StatusCode: http.StatusForbidden}

	t.Run("succeeds after transient failures", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		err := retryWithBackoff(context.Background(), time.Second, fastPolicy, "test", "retrying", isDeleteConflictError, func() error {
			attempts++
			if attempts < 3 {
				return retryableErr
			}
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if attempts != 3 {
			t.Fatalf("attempts = %d, want 3", attempts)
		}
	})

	t.Run("stops immediately on non-retryable error", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		err := retryWithBackoff(context.Background(), time.Second, fastPolicy, "test", "retrying", isDeleteConflictError, func() error {
			attempts++
			return permanentErr
		})
		if !errors.Is(err, ErrAccessDenied) {
			t.Fatalf("got %v, want ErrAccessDenied", err)
		}
		if attempts != 1 {
			t.Fatalf("attempts = %d, want 1", attempts)
		}
	})

	t.Run("returns underlying error when timeout expires", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		err := retryWithBackoff(context.Background(), 20*time.Millisecond, fastPolicy, "test", "retrying", isDeleteConflictError, func() error {
			attempts++
			return retryableErr
		})
		if !errors.Is(err, retryableErr) {
			t.Fatalf("got %v, want %v", err, retryableErr)
		}
		if attempts < 2 {
			t.Fatalf("expected multiple attempts before timeout, got %d", attempts)
		}
	})

	t.Run("respects cancelled context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		attempts := 0
		err := retryWithBackoff(ctx, time.Second, fastPolicy, "test", "retrying", isDeleteConflictError, func() error {
			attempts++
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
		if attempts != 0 {
			t.Fatalf("attempts = %d, want 0", attempts)
		}
	})
}

func TestRetryErrorClassifiers(t *testing.T) {
	t.Parallel()

	if !isConcurrentModificationError(admin.ErrInternalError) {
		t.Fatal("expected admin.ErrInternalError to be retryable")
	}
	if !isConcurrentModificationError(errors.New("SlowDown")) {
		t.Fatal("expected SlowDown string error to be retryable")
	}
	if !isConcurrentModificationError(&IAMError{Code: "SlowDown", StatusCode: http.StatusServiceUnavailable}) {
		t.Fatal("expected IAMError SlowDown to be retryable")
	}
	if isConcurrentModificationError(&IAMError{Code: "AccessDenied", StatusCode: http.StatusForbidden}) {
		t.Fatal("403 AccessDenied must not be retryable")
	}

	if !isDeleteConflictError(&IAMError{Code: "DeleteConflict", StatusCode: http.StatusConflict}) {
		t.Fatal("expected IAMError DeleteConflict to be retryable")
	}
	if isDeleteConflictError(&IAMError{Code: "NoSuchEntity", StatusCode: http.StatusNotFound}) {
		t.Fatal("404 NoSuchEntity must not match DeleteConflict")
	}

	if !isTransientSNSError(&smithy.GenericAPIError{Code: "NoSuchKey"}) {
		t.Fatal("expected smithy NoSuchKey to be transient SNS error")
	}
	if !isTransientSNSError(&smithy.GenericAPIError{Code: "SlowDown"}) {
		t.Fatal("expected smithy SlowDown to be transient SNS error")
	}
	if isTransientSNSError(&smithy.GenericAPIError{Code: "AccessDenied"}) {
		t.Fatal("smithy AccessDenied must not be transient SNS error")
	}
}

func TestIAMListGroupsForUserPagination(t *testing.T) {
	t.Parallel()

	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("Action") != "ListGroupsForUser" {
			t.Errorf("unexpected action %q", r.URL.Query().Get("Action"))
		}
		w.WriteHeader(http.StatusOK)
		if r.URL.Query().Get("Marker") == "" {
			_, _ = w.Write([]byte(`
<ListGroupsForUserResponse>
  <ListGroupsForUserResult>
    <Groups>
      <member><GroupName>devs</GroupName></member>
    </Groups>
    <IsTruncated>true</IsTruncated>
    <Marker>page2</Marker>
  </ListGroupsForUserResult>
</ListGroupsForUserResponse>`))
			return
		}
		_, _ = w.Write([]byte(`
<ListGroupsForUserResponse>
  <ListGroupsForUserResult>
    <Groups>
      <member><GroupName>ops</GroupName></member>
    </Groups>
    <IsTruncated>false</IsTruncated>
  </ListGroupsForUserResult>
</ListGroupsForUserResponse>`))
	}))
	defer srv.Close()

	client := NewIAMClient(srv.URL, "ak", "sk", "", srv.Client())
	groups, err := iamListGroupsForUser(context.Background(), client, "alice")
	if err != nil {
		t.Fatalf("iamListGroupsForUser failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if len(groups) != 2 || groups[0] != "devs" || groups[1] != "ops" {
		t.Fatalf("groups = %v, want [devs ops]", groups)
	}
}
