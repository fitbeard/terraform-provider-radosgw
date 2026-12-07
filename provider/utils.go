package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// =============================================================================
// Account Helpers
// =============================================================================

// isAccountNotFoundError reports whether err indicates that a RadosGW account
// does not exist. The Admin API returns "NoSuchKey" when an account cannot be
// found (see GetAccount after deletion); some builds may return "NoSuchAccount".
// go-ceph surfaces these as admin.errorReason values, so errors.Is against the
// exported reason works, with a defensive string match as a fallback.
func isAccountNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, admin.ErrNoSuchKey) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "NoSuchKey") || strings.Contains(msg, "NoSuchAccount")
}

// =============================================================================
// IAM Client and AWS SigV4 Signing
// =============================================================================

// HTTPClient is an interface that matches the http.Client.Do method signature.
// This allows using custom HTTP clients (e.g., with TLS configuration).
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// IAMClient provides AWS IAM-compatible API operations for RadosGW.
// This client uses AWS SigV4 signing and can be used for OIDC providers,
// roles, policies, and other IAM-like operations supported by RadosGW.
type IAMClient struct {
	Endpoint     string
	AccessKey    string
	SecretKey    string
	SessionToken string
	HTTPClient   HTTPClient
	Signer       *v4.Signer
}

// NewIAMClient creates a new IAM client for RadosGW. sessionToken is the STS
// session token when the provider authenticates with temporary (assumed-role)
// credentials, or "" for static credentials.
func NewIAMClient(endpoint, accessKey, secretKey, sessionToken string, httpClient HTTPClient) *IAMClient {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &IAMClient{
		Endpoint:     normalizeEndpoint(endpoint),
		AccessKey:    accessKey,
		SecretKey:    secretKey,
		SessionToken: sessionToken,
		HTTPClient:   httpClient,
		Signer:       v4.NewSigner(),
	}
}

// emptyPayloadHash is the SHA256 hash of an empty string
const emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	// maxResponseBodyBytes bounds how much of an HTTP response body we buffer
	// in memory (10 MiB is well above any legitimate IAM/STS/SNS XML response).
	maxResponseBodyBytes = 10 << 20
	// maxErrorBodyBytes caps raw unparseable error bodies surfaced in
	// diagnostics (e.g. HTML error pages from a misconfigured proxy).
	maxErrorBodyBytes = 1024
)

func readResponseBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxResponseBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponseBodyBytes {
		return nil, fmt.Errorf("response body exceeded maximum allowed size of %d bytes", maxResponseBodyBytes)
	}
	return body, nil
}

func truncateErrorBody(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > maxErrorBodyBytes {
		return s[:maxErrorBodyBytes] + "..."
	}
	return s
}

func (c *IAMClient) httpClient() HTTPClient {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *IAMClient) signer() *v4.Signer {
	if c.Signer != nil {
		return c.Signer
	}
	return v4.NewSigner()
}

// DoRequest executes a signed IAM API request and returns the response body.
// The service parameter should be "iam" for IAM operations or "sts" for STS operations.
func (c *IAMClient) DoRequest(ctx context.Context, params url.Values, service string) ([]byte, error) {
	// Build the full URL with query parameters
	reqURL := fmt.Sprintf("%s?%s", joinEndpointPath(c.Endpoint, ""), params.Encode())

	tflog.Debug(ctx, "Making IAM API request", map[string]interface{}{
		"action":   params.Get("Action"),
		"service":  service,
		"endpoint": c.Endpoint,
	})

	req, err := http.NewRequestWithContext(ctx, "POST", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// Set required headers
	req.Header.Set("Host", req.URL.Host)

	// Create credentials for signing
	credentials := aws.Credentials{
		AccessKeyID:     c.AccessKey,
		SecretAccessKey: c.SecretKey,
		SessionToken:    c.SessionToken,
	}

	// Sign the request using AWS SDK v4 signer
	// Using empty region for RadosGW compatibility
	// The service is typically "iam" for IAM operations, but RadosGW uses "s3" for signing
	err = c.signer().SignHTTP(ctx, credentials, req, emptyPayloadHash, "s3", "", time.Now())
	if err != nil {
		return nil, fmt.Errorf("failed to sign request: %w", err)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readResponseBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// Do not log raw response bodies: IAM/STS responses can contain plaintext
	// secret access keys and temporary session tokens.
	tflog.Debug(ctx, "Received IAM API response", map[string]interface{}{
		"action":      params.Get("Action"),
		"status_code": resp.StatusCode,
		"body_bytes":  len(body),
	})

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseIAMErrorResponse(resp.StatusCode, body, params.Get("Action"))
	}

	return body, nil
}

// =============================================================================
// IAM Error Types
// =============================================================================

// IAMErrorResponse represents an AWS IAM-style error response.
type IAMErrorResponse struct {
	XMLName xml.Name `xml:"ErrorResponse"`
	Error   struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Error"`
	RequestID string `xml:"RequestId"`
}

// S3ErrorResponse represents an S3-style error response (used for SNS).
type S3ErrorResponse struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

// IAMError represents a parsed IAM API error.
type IAMError struct {
	Code       string
	Message    string
	StatusCode int
	Action     string
}

func (e *IAMError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s (HTTP %d)", e.Code, e.Message, e.StatusCode)
	}
	return fmt.Sprintf("%s (HTTP %d)", e.Code, e.StatusCode)
}

// Is implements error comparison for IAMError.
func (e *IAMError) Is(target error) bool {
	t, ok := target.(*IAMError)
	if !ok {
		return false
	}
	return e.Code == t.Code
}

// Common IAM error codes
var (
	ErrNoSuchEntity        = &IAMError{Code: "NoSuchEntity"}
	ErrEntityAlreadyExists = &IAMError{Code: "EntityAlreadyExists"}
	ErrMalformedInput      = &IAMError{Code: "MalformedInput"}
	ErrInvalidInput        = &IAMError{Code: "InvalidInput"}
	ErrLimitExceeded       = &IAMError{Code: "LimitExceeded"}
	ErrAccessDenied        = &IAMError{Code: "AccessDenied"}
)

func parseIAMErrorResponse(statusCode int, body []byte, action string) error {
	// Check for specific HTTP status codes first
	if statusCode == 405 {
		return &IAMError{
			Code:       "MethodNotAllowed",
			Message:    fmt.Sprintf("operation not supported: %s. This may require a newer Ceph version.", action),
			StatusCode: statusCode,
			Action:     action,
		}
	}

	// Try to parse XML error response (IAM-style <ErrorResponse>)
	var errResp IAMErrorResponse
	if err := xml.Unmarshal(body, &errResp); err == nil && errResp.Error.Code != "" {
		return &IAMError{
			Code:       errResp.Error.Code,
			Message:    errResp.Error.Message,
			StatusCode: statusCode,
			Action:     action,
		}
	}

	// Try to parse S3-style <Error> response (e.g. SNS returns this format)
	var s3Err S3ErrorResponse
	if err := xml.Unmarshal(body, &s3Err); err == nil && s3Err.Code != "" {
		return &IAMError{
			Code:       s3Err.Code,
			Message:    s3Err.Message,
			StatusCode: statusCode,
			Action:     action,
		}
	}

	// Fallback for unparseable responses (bounded to prevent huge HTML dumps)
	return &IAMError{
		Code:       "UnknownError",
		Message:    truncateErrorBody(body),
		StatusCode: statusCode,
		Action:     action,
	}
}

// DoPostRequest executes a signed API request with parameters sent in the
// POST body as application/x-www-form-urlencoded, rather than in the URL
// query string.  This is required for SNS CreateTopic because RadosGW only
// parses Attributes.entry.N.key/value parameters from the POST body.
func (c *IAMClient) DoPostRequest(ctx context.Context, params url.Values, service string) ([]byte, error) {
	tflog.Debug(ctx, "Making API POST-body request", map[string]interface{}{
		"action":   params.Get("Action"),
		"service":  service,
		"endpoint": c.Endpoint,
	})

	encodedBody := params.Encode()
	req, err := http.NewRequestWithContext(ctx, "POST", joinEndpointPath(c.Endpoint, ""), strings.NewReader(encodedBody))
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Host", req.URL.Host)

	credentials := aws.Credentials{
		AccessKeyID:     c.AccessKey,
		SecretAccessKey: c.SecretKey,
		SessionToken:    c.SessionToken,
	}

	payloadHash := HashPayload([]byte(encodedBody))
	err = c.signer().SignHTTP(ctx, credentials, req, payloadHash, "s3", "", time.Now())
	if err != nil {
		return nil, fmt.Errorf("failed to sign request: %w", err)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := readResponseBody(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// Do not log raw response bodies: STS/IAM POST responses can contain
	// plaintext temporary secret keys and session tokens.
	tflog.Debug(ctx, "Received API POST-body response", map[string]interface{}{
		"action":      params.Get("Action"),
		"status_code": resp.StatusCode,
		"body_bytes":  len(body),
	})

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseIAMErrorResponse(resp.StatusCode, body, params.Get("Action"))
	}

	return body, nil
}

// HashPayload computes the SHA256 hash of a payload.
func HashPayload(payload []byte) string {
	if len(payload) == 0 {
		return emptyPayloadHash
	}
	hash := sha256.Sum256(payload)
	return hex.EncodeToString(hash[:])
}

// safeUint64ToInt64 converts a uint64 to int64, clamping at math.MaxInt64.
func safeUint64ToInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// safeInt64ToInt32 converts an int64 to int32, clamping to [math.MinInt32, math.MaxInt32].
func safeInt64ToInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}

// normalizeQuotaLimit maps RadosGW's negative unlimited quota sentinel values
// (such as -1 or -1024 when max_size_kb=-1 is converted to bytes) to -1.
func normalizeQuotaLimit(v int64) int64 {
	if v < 0 {
		return -1
	}
	return v
}
