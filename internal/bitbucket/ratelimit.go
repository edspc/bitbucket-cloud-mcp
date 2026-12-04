package bitbucket

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Bitbucket's undocumented reset hint is treated as seconds within the rolling
// quota window, so a reset timestamp cannot be mistaken for a wait in seconds.
const maxRateLimitReset = time.Hour

const rateLimitDocs = "https://support.atlassian.com/bitbucket-cloud/docs/api-request-limits/"

// RateLimited reports whether err is Bitbucket refusing a request over its rate limit, and how
// long the response said to wait; zero when it did not say.
func RateLimited(err error) (time.Duration, bool) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		return 0, false
	}
	return apiErr.RetryAfter, true
}

// rateLimitWait is how long a 429 response says to wait: by Retry-After first, in seconds or as
// a date, and else by X-RateLimit-Reset, the seconds until the limit resets, which Bitbucket
// sends without documenting it. Each caller decides how long it can wait.
func rateLimitWait(h http.Header, now time.Time) (time.Duration, string) {
	if wait := retryAfterWait(h.Get("Retry-After"), now); wait > 0 {
		return wait, "Retry-After"
	}
	if wait := rateLimitSeconds(h.Get("X-RateLimit-Reset")); wait > 0 && wait <= maxRateLimitReset {
		return wait, "X-RateLimit-Reset"
	}
	return 0, ""
}

func retryAfterWait(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if when, err := http.ParseTime(value); err == nil {
		// The date has whole seconds; against the start of the current second the wait is
		// rounded up to them.
		return max(0, when.Sub(now.Truncate(time.Second)))
	}
	return rateLimitSeconds(value)
}

func rateLimitSeconds(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" || strings.Trim(value, "0123456789") != "" {
		return 0
	}
	seconds, err := strconv.ParseUint(value, 10, 64)
	if err != nil || seconds > uint64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(seconds) * time.Second
}

func reportedRateLimit(h http.Header) (int, string) {
	limit, err := strconv.Atoi(strings.TrimSpace(h.Get("X-RateLimit-Limit")))
	if err != nil || limit <= 0 {
		limit = 0
	}
	resource := h.Get("X-RateLimit-Resource")
	if len(resource) > 40 || strings.Trim(resource, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
		resource = ""
	}
	return limit, resource
}

func (e *APIError) rateLimitAdvice() string {
	if e.detailsWithheld {
		return "Rate-limit headers were withheld for this secret-bearing request. Pause and use backoff. Check the current limits: " + rateLimitDocs
	}
	quota := "Bitbucket did not report the quota for this request. Check the current limits for this endpoint and credential type: " + rateLimitDocs
	if e.requestsPerHour > 0 {
		quota = fmt.Sprintf("Bitbucket reports a total quota of %d requests per rolling hour (X-RateLimit-Limit).", e.requestsPerHour)
	}
	if e.rateLimitResource != "" {
		quota = fmt.Sprintf("Resource group %q. ", e.rateLimitResource) + quota
	}
	switch e.retrySource {
	case "Retry-After":
		if e.RetryAfter == time.Duration(math.MaxInt64) {
			return "Retry-After exceeds the supported duration. Check the current limits before retrying: " + rateLimitDocs
		}
		return fmt.Sprintf("Wait at least %d seconds before retrying (Retry-After). ", int(e.RetryAfter/time.Second)) + quota
	case "X-RateLimit-Reset":
		return fmt.Sprintf("Bitbucket sent a reset hint of %d seconds (X-RateLimit-Reset). Wait before retrying. ", int(e.RetryAfter/time.Second)) + quota
	default:
		return "Bitbucket did not report a usable retry time. Pause requests and use backoff before retrying. " + quota
	}
}
