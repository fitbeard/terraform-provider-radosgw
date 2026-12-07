package provider

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

// normalizeEndpoint trims surrounding whitespace and any trailing slashes from
// a RadosGW endpoint URL so downstream clients and path builders never produce
// double slashes.
func normalizeEndpoint(endpoint string) string {
	return strings.TrimRight(strings.TrimSpace(endpoint), "/")
}

// validateEndpoint parses and validates a normalized RadosGW endpoint URL.
// It requires an http or https scheme, a non-empty host, and no query string or
// fragment (which would break downstream query-parameter encoding).
func validateEndpoint(endpoint string) (*url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid endpoint URL %q: %w", endpoint, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("invalid endpoint URL %q: scheme must be http or https", endpoint)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("invalid endpoint URL %q: host must not be empty", endpoint)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid endpoint URL %q: query string and fragment are not allowed", endpoint)
	}
	return u, nil
}

// joinEndpointPath appends subPath to base with a single slash separator while
// preserving any existing path prefix on base (for example, a reverse-proxy
// prefix or a future custom /admin or /sts path). An empty or slash-only
// subPath resolves to base + "/".
func joinEndpointPath(base, subPath string) string {
	base = normalizeEndpoint(base)
	sub := strings.TrimSpace(subPath)
	if sub == "" || strings.Trim(sub, "/") == "" {
		return base + "/"
	}
	cleaned := path.Clean("/" + sub)
	if cleaned == "/" {
		return base + "/"
	}
	return base + cleaned
}
