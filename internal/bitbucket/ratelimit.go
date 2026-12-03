package bitbucket

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRateLimitWait bounds the wait a 429 response may ask for. Bitbucket counts requests over a
// rolling hour, so a longer wait is a misread header, such as a reset given as a moment rather
// than in seconds.
const maxRateLimitWait = time.Hour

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
// sends without documenting it. It is zero when neither says a wait within maxRateLimitWait.
func rateLimitWait(h http.Header, now time.Time) (time.Duration, string) {
	retryAfter := h.Get("Retry-After")
	if when, err := http.ParseTime(retryAfter); err == nil {
		// The date has whole seconds; against the start of the current second the wait is
		// rounded up to them.
		if wait := when.Sub(now.Truncate(time.Second)); wait > 0 && wait <= maxRateLimitWait {
			return wait, "Retry-After"
		}
	} else if wait := waitSeconds(retryAfter); wait > 0 {
		return wait, "Retry-After"
	}
	if wait := waitSeconds(h.Get("X-RateLimit-Reset")); wait > 0 {
		return wait, "X-RateLimit-Reset"
	}
	return 0, ""
}

// waitSeconds reads a wait given in seconds; zero when v is not one within maxRateLimitWait.
func waitSeconds(v string) time.Duration {
	s, err := strconv.Atoi(v)
	// Bounded before the conversion, which would overflow for huge values.
	if err != nil || s <= 0 || s > int(maxRateLimitWait/time.Second) {
		return 0
	}
	return time.Duration(s) * time.Second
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
		return fmt.Sprintf("Wait at least %d seconds before retrying (Retry-After). ", int(e.RetryAfter/time.Second)) + quota
	case "X-RateLimit-Reset":
		return fmt.Sprintf("Bitbucket sent a reset hint of %d seconds (X-RateLimit-Reset). Wait before retrying. ", int(e.RetryAfter/time.Second)) + quota
	default:
		return "Bitbucket did not report a usable retry time. Pause requests and use backoff before retrying. " + quota
	}
}
