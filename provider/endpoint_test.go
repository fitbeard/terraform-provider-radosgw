package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestNormalizeEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain endpoint",
			in:   "http://127.0.0.1:7480",
			want: "http://127.0.0.1:7480",
		},
		{
			name: "single trailing slash",
			in:   "https://s3.example.com/",
			want: "https://s3.example.com",
		},
		{
			name: "multiple trailing slashes and whitespace",
			in:   "  https://s3.example.com///  ",
			want: "https://s3.example.com",
		},
		{
			name: "proxy path prefix with trailing slash",
			in:   "https://proxy.example.com/rgw/",
			want: "https://proxy.example.com/rgw",
		},
		{
			name: "empty and whitespace",
			in:   "   ",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := normalizeEndpoint(tt.in); got != tt.want {
				t.Fatalf("normalizeEndpoint(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestJoinEndpointPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    string
		subPath string
		want    string
	}{
		{
			name:    "root empty subpath",
			base:    "http://127.0.0.1:7480",
			subPath: "",
			want:    "http://127.0.0.1:7480/",
		},
		{
			name:    "trailing slash with empty subpath",
			base:    "http://127.0.0.1:7480/",
			subPath: "",
			want:    "http://127.0.0.1:7480/",
		},
		{
			name:    "multiple slashes on both sides",
			base:    "http://127.0.0.1:7480///",
			subPath: "///",
			want:    "http://127.0.0.1:7480/",
		},
		{
			name:    "admin path with trailing slash on base",
			base:    "https://s3.example.com/",
			subPath: "/admin/bucket",
			want:    "https://s3.example.com/admin/bucket",
		},
		{
			name:    "admin path without leading slash",
			base:    "https://s3.example.com/",
			subPath: "admin/bucket",
			want:    "https://s3.example.com/admin/bucket",
		},
		{
			name:    "duplicate slashes inside subpath",
			base:    "https://s3.example.com/",
			subPath: "///admin//bucket/",
			want:    "https://s3.example.com/admin/bucket",
		},
		{
			name:    "preserves reverse proxy base prefix",
			base:    "https://proxy.example.com/rgw/",
			subPath: "/admin/bucket",
			want:    "https://proxy.example.com/rgw/admin/bucket",
		},
		{
			name:    "custom sts subpath",
			base:    "https://s3.example.com/",
			subPath: "/custom-sts",
			want:    "https://s3.example.com/custom-sts",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := joinEndpointPath(tt.base, tt.subPath); got != tt.want {
				t.Fatalf("joinEndpointPath(%q, %q) = %q, want %q", tt.base, tt.subPath, got, tt.want)
			}
		})
	}
}

func TestIAMClient_TrailingSlashEndpoint(t *testing.T) {
	t.Parallel()

	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<Response/>"))
	}))
	defer srv.Close()

	client := NewIAMClient(srv.URL+"///", "ak", "sk", "", srv.Client())
	if client.Endpoint != srv.URL {
		t.Fatalf("client.Endpoint = %q, want %q", client.Endpoint, srv.URL)
	}

	params := url.Values{"Action": {"GetRole"}}
	if _, err := client.DoRequest(context.Background(), params, "iam"); err != nil {
		t.Fatalf("DoRequest failed: %v", err)
	}
	if _, err := client.DoPostRequest(context.Background(), params, "sts"); err != nil {
		t.Fatalf("DoPostRequest failed: %v", err)
	}

	if len(gotPaths) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(gotPaths))
	}
	for i, p := range gotPaths {
		if p != "/" {
			t.Fatalf("request %d path = %q, want %q", i, p, "/")
		}
	}
}

func TestAssumeRoleWithWebIdentity_TrailingSlashEndpoint(t *testing.T) {
	t.Parallel()

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`
<AssumeRoleWithWebIdentityResponse>
  <AssumeRoleWithWebIdentityResult>
    <Credentials>
      <AccessKeyId>AKIAEXAMPLE</AccessKeyId>
      <SecretAccessKey>SECRETEXAMPLE</SecretAccessKey>
      <SessionToken>TOKENEXAMPLE</SessionToken>
      <Expiration>2030-01-01T00:00:00Z</Expiration>
    </Credentials>
  </AssumeRoleWithWebIdentityResult>
</AssumeRoleWithWebIdentityResponse>`))
	}))
	defer srv.Close()

	creds, err := assumeRoleWithWebIdentity(context.Background(), srv.URL+"///", srv.Client(), assumeRoleWithWebIdentityParams{
		RoleARN:          "arn:aws:iam:::role/test",
		RoleSessionName:  "session",
		WebIdentityToken: "jwt-token",
	})
	if err != nil {
		t.Fatalf("assumeRoleWithWebIdentity failed: %v", err)
	}
	if gotPath != "/" {
		t.Fatalf("request path = %q, want %q", gotPath, "/")
	}
	if creds.AccessKeyID != "AKIAEXAMPLE" {
		t.Fatalf("AccessKeyID = %q, want AKIAEXAMPLE", creds.AccessKeyID)
	}
}
