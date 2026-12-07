package provider

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{name: "valid http", in: "http://127.0.0.1:7480"},
		{name: "valid https with proxy path", in: "https://proxy.example.com/rgw"},
		{name: "missing scheme", in: "127.0.0.1:7480", wantErr: true},
		{name: "unsupported scheme", in: "ftp://s3.example.com", wantErr: true},
		{name: "missing host", in: "https://", wantErr: true},
		{name: "query string rejected", in: "https://s3.example.com?foo=bar", wantErr: true},
		{name: "fragment rejected", in: "https://s3.example.com#frag", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, err := validateEndpoint(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("validateEndpoint(%q) = %v, want error", tt.in, u)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateEndpoint(%q) unexpected error: %v", tt.in, err)
			}
			if u == nil || u.Host == "" {
				t.Fatalf("validateEndpoint(%q) returned invalid URL %v", tt.in, u)
			}
		})
	}
}

func TestNewHTTPClient_ClonesDefaultTransport(t *testing.T) {
	t.Parallel()

	tlsCfg := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // unit test for TLS config propagation
	client := newHTTPClient(tlsCfg)

	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if tr == http.DefaultTransport {
		t.Fatal("expected cloned transport, got http.DefaultTransport directly")
	}
	if tr.TLSClientConfig != tlsCfg {
		t.Fatal("expected custom TLSClientConfig to be applied")
	}
	if tr.Proxy == nil {
		t.Fatal("expected Proxy function from http.DefaultTransport to be preserved")
	}
	if !tr.ForceAttemptHTTP2 {
		t.Fatal("expected ForceAttemptHTTP2 to remain enabled")
	}
	if tr.TLSHandshakeTimeout <= 0 {
		t.Fatalf("expected positive TLSHandshakeTimeout, got %v", tr.TLSHandshakeTimeout)
	}
	if tr.IdleConnTimeout <= 0 {
		t.Fatalf("expected positive IdleConnTimeout, got %v", tr.IdleConnTimeout)
	}
	if tr.MaxIdleConns < defaultMaxIdleConns {
		t.Fatalf("MaxIdleConns = %d, want >= %d", tr.MaxIdleConns, defaultMaxIdleConns)
	}
	if tr.MaxIdleConnsPerHost < defaultMaxIdleConnsPerHost {
		t.Fatalf("MaxIdleConnsPerHost = %d, want >= %d", tr.MaxIdleConnsPerHost, defaultMaxIdleConnsPerHost)
	}
}

func TestReadResponseBodyAndTruncateErrorBody(t *testing.T) {
	t.Parallel()

	small := []byte("hello world")
	got, err := readResponseBody(bytes.NewReader(small))
	if err != nil {
		t.Fatalf("unexpected error for small body: %v", err)
	}
	if !bytes.Equal(got, small) {
		t.Fatalf("got %q, want %q", got, small)
	}

	oversized := bytes.Repeat([]byte("a"), maxResponseBodyBytes+1)
	if _, err := readResponseBody(bytes.NewReader(oversized)); err == nil {
		t.Fatal("expected error for oversized response body")
	}

	longErr := bytes.Repeat([]byte("x"), maxErrorBodyBytes+50)
	truncated := truncateErrorBody(longErr)
	if len(truncated) != maxErrorBodyBytes+3 || !strings.HasSuffix(truncated, "...") {
		t.Fatalf("unexpected truncated length %d (%q)", len(truncated), truncated[len(truncated)-10:])
	}
}

func TestParseIAMErrorResponseAndConcurrencyRetry(t *testing.T) {
	t.Parallel()

	t.Run("405 returns MethodNotAllowed", func(t *testing.T) {
		t.Parallel()
		err := parseIAMErrorResponse(http.StatusMethodNotAllowed, []byte("ignored"), "GetCallerIdentity")
		var iamErr *IAMError
		if !errors.As(err, &iamErr) || iamErr.Code != "MethodNotAllowed" {
			t.Fatalf("got %v, want MethodNotAllowed IAMError", err)
		}
		if isConcurrentModificationError(err) {
			t.Fatal("405 MethodNotAllowed must not be retried")
		}
	})

	t.Run("IAM XML ErrorResponse", func(t *testing.T) {
		t.Parallel()
		body := []byte(`<ErrorResponse><Error><Code>NoSuchEntity</Code><Message>Role not found</Message></Error></ErrorResponse>`)
		err := parseIAMErrorResponse(http.StatusNotFound, body, "GetRole")
		if !errors.Is(err, ErrNoSuchEntity) {
			t.Fatalf("expected ErrNoSuchEntity, got %v", err)
		}
	})

	t.Run("S3 XML Error", func(t *testing.T) {
		t.Parallel()
		body := []byte(`<Error><Code>ConcurrentModification</Code><Message>try again</Message></Error>`)
		err := parseIAMErrorResponse(http.StatusConflict, body, "CreateTopic")
		if !isConcurrentModificationError(err) {
			t.Fatalf("expected ConcurrentModification IAMError to be retryable: %v", err)
		}
	})

	t.Run("unparseable 4xx is not retried as concurrent modification", func(t *testing.T) {
		t.Parallel()
		err := parseIAMErrorResponse(http.StatusForbidden, []byte("<html>Access Denied</html>"), "GetRole")
		var iamErr *IAMError
		if !errors.As(err, &iamErr) || iamErr.Code != "UnknownError" || iamErr.StatusCode != http.StatusForbidden {
			t.Fatalf("unexpected parsed error: %v", err)
		}
		if isConcurrentModificationError(err) {
			t.Fatal("403 UnknownError must not be treated as concurrent modification")
		}
	})

	t.Run("unparseable 5xx is retried", func(t *testing.T) {
		t.Parallel()
		err := parseIAMErrorResponse(http.StatusInternalServerError, []byte("internal error"), "CreateTopic")
		if !isConcurrentModificationError(err) {
			t.Fatalf("expected 500 IAMError to be retryable: %v", err)
		}
	})

	t.Run("go-ceph style UnknownError string remains retryable", func(t *testing.T) {
		t.Parallel()
		if !isConcurrentModificationError(errors.New("UnknownError")) {
			t.Fatal("expected non-IAMError UnknownError to remain retryable")
		}
	})
}

func TestSTSErrorHandlingDoesNotLeakSecrets(t *testing.T) {
	t.Parallel()

	const leakedSecret = "SUPER_SECRET_KEY_VALUE_12345"

	t.Run("AssumeRole incomplete credentials does not echo body", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<AssumeRoleResponse><AssumeRoleResult><Credentials><AccessKeyId>AKIA</AccessKeyId><SecretAccessKey>` + leakedSecret + `</SecretAccessKey></Credentials></AssumeRoleResult></AssumeRoleResponse>`))
		}))
		defer srv.Close()

		client := NewIAMClient(srv.URL, "ak", "sk", "", srv.Client())
		_, err := assumeRole(context.Background(), client, assumeRoleParams{
			RoleARN:         "arn:aws:iam:::role/test",
			RoleSessionName: "sess",
		})
		if err == nil {
			t.Fatal("expected error when SessionToken is missing")
		}
		if strings.Contains(err.Error(), leakedSecret) {
			t.Fatalf("error leaked secret: %v", err)
		}
	})

	t.Run("AssumeRoleWithWebIdentity parses XML error and does not echo malformed body secrets", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<ErrorResponse><Error><Code>AccessDenied</Code><Message>Not authorized</Message></Error></ErrorResponse>`))
		}))
		defer srv.Close()

		_, err := assumeRoleWithWebIdentity(context.Background(), srv.URL, srv.Client(), assumeRoleWithWebIdentityParams{
			RoleARN:          "arn:aws:iam:::role/test",
			RoleSessionName:  "sess",
			WebIdentityToken: "jwt",
		})
		if !errors.Is(err, ErrAccessDenied) {
			t.Fatalf("expected ErrAccessDenied, got %v", err)
		}
	})

	t.Run("AssumeRoleWithWebIdentity malformed XML does not echo body", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<broken>` + leakedSecret))
		}))
		defer srv.Close()

		_, err := assumeRoleWithWebIdentity(context.Background(), srv.URL, srv.Client(), assumeRoleWithWebIdentityParams{
			RoleARN:          "arn:aws:iam:::role/test",
			RoleSessionName:  "sess",
			WebIdentityToken: "jwt",
		})
		if err == nil {
			t.Fatal("expected XML parse error")
		}
		if strings.Contains(err.Error(), leakedSecret) {
			t.Fatalf("error leaked secret: %v", err)
		}
	})
}
