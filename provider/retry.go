package provider

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/aws/smithy-go"
	"github.com/ceph/go-ceph/rgw/admin"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	// DefaultOperationTimeout is the default timeout for retryable operations.
	DefaultOperationTimeout = 2 * time.Minute

	// SNSTransientRetryTimeout bounds retries of transient SNS/notification errors.
	// Contention on RadosGW's shared per-owner topic metadata resolves in well
	// under a second, so a short window absorbs it while a genuinely persistent
	// error (e.g. a real missing bucket) still surfaces quickly.
	SNSTransientRetryTimeout = 30 * time.Second

	// DeleteConflictRetryTimeout bounds retries of transient DeleteConflict
	// errors when Terraform deletes an IAM group/user/role right after removing
	// its members or policies and RGW metadata is still settling.
	DeleteConflictRetryTimeout = 15 * time.Second
)

type retryPolicy struct {
	initialDelay time.Duration
	maxDelay     time.Duration
}

var defaultRetryPolicy = retryPolicy{
	initialDelay: 100 * time.Millisecond,
	maxDelay:     2 * time.Second,
}

// jitteredDelay applies equal jitter in [d/2, d) so concurrent retries against
// the same RGW metadata object do not collide in lockstep.
func jitteredDelay(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	half := d / 2
	if half == 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half))) //nolint:gosec // non-cryptographic retry jitter
}

// retryWithBackoff runs fn until it succeeds, returns a non-retryable error,
// the timeout expires, or ctx is cancelled. When timeout expires, it returns the
// last error from fn so callers see the underlying RGW diagnostic.
func retryWithBackoff(
	ctx context.Context,
	timeout time.Duration,
	policy retryPolicy,
	operation string,
	logMsg string,
	shouldRetry func(error) bool,
	fn func() error,
) error {
	deadline := time.Now().Add(timeout)
	delay := policy.initialDelay
	if delay <= 0 {
		delay = defaultRetryPolicy.initialDelay
	}
	maxDelay := policy.maxDelay
	if maxDelay < delay {
		maxDelay = delay
	}

	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		err := fn()
		if err == nil {
			return nil
		}
		if !shouldRetry(err) {
			return err
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}

		wait := jitteredDelay(delay)
		if wait > remaining {
			wait = remaining
		}

		tflog.Debug(ctx, logMsg, map[string]any{
			"operation": operation,
			"attempt":   attempt,
			"backoff":   wait.String(),
			"error":     err.Error(),
		})

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}

		delay *= 2
		if delay > maxDelay {
			delay = maxDelay
		}
	}
}

// isConcurrentModificationError reports whether err is a transient
// concurrent-metadata-modification or transient overload failure safe to retry.
//
// RadosGW serializes writes to an owner's shared metadata object (user keys,
// subusers, caps, quota, account, bucket ownership) with optimistic concurrency.
// When several of these are mutated for the same owner in parallel, a collision
// occurs:
//   - some releases return the explicit "ConcurrentModification" code;
//   - Squid/Umbrella return a generic HTTP 500, which the go-ceph Admin API
//     stringifies as the code "UnknownError";
//   - loaded gateways may also return "SlowDown" / "ServiceUnavailable" / 500.
func isConcurrentModificationError(err error) bool {
	if err == nil {
		return false
	}
	// For parsed IAM/STS/SNS errors, only retry explicit ConcurrentModification,
	// throttling/overload codes, or 5xx responses — never treat an unparseable
	// 4xx body (mapped to Code="UnknownError") as a retryable concurrency error.
	var iamErr *IAMError
	if errors.As(err, &iamErr) {
		if iamErr.StatusCode >= 500 {
			return true
		}
		switch iamErr.Code {
		case "ConcurrentModification", "SlowDown", "ServiceUnavailable", "InternalError":
			return true
		}
		return false
	}
	if errors.Is(err, admin.ErrInternalError) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "ConcurrentModification") ||
		strings.Contains(msg, "UnknownError") ||
		strings.Contains(msg, "SlowDown") ||
		strings.Contains(msg, "ServiceUnavailable")
}

// retryOnConcurrentModification wraps an operation with jittered exponential
// backoff for transient concurrent-modification and overload errors.
func retryOnConcurrentModification(ctx context.Context, operation string, fn func() error) error {
	err := retryWithBackoff(
		ctx,
		DefaultOperationTimeout,
		defaultRetryPolicy,
		operation,
		"ConcurrentModification detected, retrying",
		isConcurrentModificationError,
		fn,
	)
	if err != nil {
		tflog.Warn(ctx, "Operation failed", map[string]any{
			"operation": operation,
			"error":     err.Error(),
		})
	}
	return err
}

// retryOnNotFound wraps an operation with retry logic for transient "not found"
// errors to handle eventual consistency right after creation.
func retryOnNotFound(ctx context.Context, operation string, isNotFound func(error) bool, fn func() error) error {
	return retryWithBackoff(
		ctx,
		DefaultOperationTimeout,
		defaultRetryPolicy,
		operation,
		"Resource not yet visible, retrying",
		isNotFound,
		fn,
	)
}

// isTransientSNSError reports whether err from an SNS topic or bucket-notification
// operation is transient and worth retrying. Under concurrent topic churn for the
// same owner, RadosGW's shared topic metadata can be briefly inconsistent, so
// PutBucketNotificationConfiguration may return NoSuchKey, and CreateTopic/
// SetTopicAttributes/DeleteTopic may return 5xx or ConcurrentModification.
func isTransientSNSError(err error) bool {
	if err == nil {
		return false
	}
	if isConcurrentModificationError(err) {
		return true
	}

	// API errors, e.g. from PutBucketNotificationConfiguration.
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "InternalError", "ServiceUnavailable", "SlowDown", "RequestTimeout":
			return true
		}
	}

	// IAM/SNS client errors: any 5xx (handled above) plus transient contention codes.
	var iamErr *IAMError
	if errors.As(err, &iamErr) {
		switch iamErr.Code {
		case "NoSuchKey", "InternalError", "ServiceUnavailable", "SlowDown":
			return true
		}
	}

	return false
}

// retryOnTransientSNSError wraps an SNS topic or bucket-notification operation
// with retry logic for transient errors (see isTransientSNSError).
func retryOnTransientSNSError(ctx context.Context, operation string, fn func() error) error {
	return retryWithBackoff(
		ctx,
		SNSTransientRetryTimeout,
		defaultRetryPolicy,
		operation,
		"Transient SNS error, retrying",
		isTransientSNSError,
		fn,
	)
}

// isDeleteConflictError reports whether err is a transient DeleteConflict
// (HTTP 409) or concurrent-modification error during IAM entity teardown.
func isDeleteConflictError(err error) bool {
	if err == nil {
		return false
	}
	if isConcurrentModificationError(err) {
		return true
	}
	var iamErr *IAMError
	if errors.As(err, &iamErr) {
		return iamErr.Code == "DeleteConflict"
	}
	return false
}

// retryOnDeleteConflict retries IAM DeleteGroup/DeleteUser/DeleteRole briefly
// when RGW metadata still reflects recently detached policies or removed group
// members from the same Terraform destroy graph.
func retryOnDeleteConflict(ctx context.Context, operation string, fn func() error) error {
	return retryWithBackoff(
		ctx,
		DeleteConflictRetryTimeout,
		defaultRetryPolicy,
		operation,
		"Transient DeleteConflict detected, retrying",
		isDeleteConflictError,
		fn,
	)
}
