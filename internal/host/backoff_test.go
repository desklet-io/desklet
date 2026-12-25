package host

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/desklet-io/desklet/internal/hostapi"
)

func TestRetryWait(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		min, max time.Duration
	}{
		{name: "jitter around the delay", err: &hostapi.APIError{Status: http.StatusServiceUnavailable},
			min: 800 * time.Millisecond, max: 1200 * time.Millisecond},
		{name: "Retry-After wins", err: &hostapi.APIError{Status: http.StatusTooManyRequests, RetryAfter: 7 * time.Second},
			min: 7 * time.Second, max: 7 * time.Second},
		{name: "a long Retry-After is capped", err: &hostapi.APIError{Status: http.StatusTooManyRequests, RetryAfter: time.Hour},
			min: maxBackoff, max: maxBackoff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for range 50 {
				got := retryWait(time.Second, tt.err)
				assert.GreaterOrEqual(t, got, tt.min)
				assert.LessOrEqual(t, got, tt.max)
			}
		})
	}
}

func TestBackoff_next(t *testing.T) {
	t.Parallel()

	b := backoff{base: 20 * time.Second}
	err := &hostapi.APIError{Status: http.StatusServiceUnavailable}

	b.next(err)
	b.next(err)
	assert.Equal(t, maxBackoff, b.delay, "the delay doubles up to the cap")
	assert.LessOrEqual(t, b.next(err), maxBackoff*12/10)

	b.reset()
	assert.Equal(t, 20*time.Second, b.delay)
}

func TestPermanent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "400", err: &hostapi.APIError{Status: http.StatusBadRequest}, want: true},
		{name: "409", err: &hostapi.APIError{Status: http.StatusConflict}, want: true},
		{name: "429", err: &hostapi.APIError{Status: http.StatusTooManyRequests}, want: false},
		{name: "500", err: &hostapi.APIError{Status: http.StatusInternalServerError}, want: false},
		{name: "a 409 the server says to retry later", err: &hostapi.APIError{Status: http.StatusConflict,
			Retry: hostapi.RetryLater}, want: false},
		{name: "a 503 the server says not to retry", err: &hostapi.APIError{Status: http.StatusServiceUnavailable,
			Retry: hostapi.RetryNo}, want: true},
		{name: "network", err: fmt.Errorf("dial: %w", assert.AnError), want: false},
		{name: "unauthorized", err: fmt.Errorf("sync: %w", hostapi.ErrUnauthorized), want: true},
		{name: "update required", err: &hostapi.UpdateRequiredError{}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, permanent(tt.err))
		})
	}
}
