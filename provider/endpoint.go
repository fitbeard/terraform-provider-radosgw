package provider

import (
	"path"
	"strings"
)

// normalizeEndpoint trims surrounding whitespace and any trailing slashes from
// a RadosGW endpoint URL so downstream clients and path builders never produce
// double slashes.
func normalizeEndpoint(endpoint string) string {
	return strings.TrimRight(strings.TrimSpace(endpoint), "/")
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
