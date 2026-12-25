package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStripURL(t *testing.T) {
	inner := errors.New("connection refused")
	got := StripURL(&url.Error{Op: "Get", URL: "https://r2.example/obj?X-Amz-Signature=secret", Err: inner})
	assert.Equal(t, "Get r2.example: connection refused", got.Error())
	assert.ErrorIs(t, got, inner)
}

func TestParseRetryAfter(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want time.Duration
	}{
		{name: "seconds", in: "7", want: 7 * time.Second},
		{name: "zero", in: "0", want: 0},
		{name: "past date", in: time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat), want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ParseRetryAfter(tc.in))
		})
	}

	t.Run("future date", func(t *testing.T) {
		got := ParseRetryAfter(time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat))
		assert.Greater(t, got, 28*time.Second)
		assert.LessOrEqual(t, got, 30*time.Second)
	})
}

func TestExcerpt(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "short trimmed", in: "  bad gateway \n", want: "bad gateway"},
		{name: "exactly the limit", in: strings.Repeat("x", 200), want: strings.Repeat("x", 200)},
		{name: "long cut", in: strings.Repeat("x", 500), want: strings.Repeat("x", 200) + "…"},
		{name: "cut inside a rune", in: strings.Repeat("x", 199) + "é" + "tail", want: strings.Repeat("x", 199) + "…"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, Excerpt([]byte(tc.in)))
		})
	}
}

func TestSleep(t *testing.T) {
	tests := []struct {
		name    string
		cancel  bool
		d       time.Duration
		wantErr error
	}{
		{name: "elapses", d: time.Millisecond},
		{name: "canceled", cancel: true, d: time.Hour, wantErr: context.Canceled},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}

			start := time.Now()
			err := Sleep(ctx, tc.d)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Less(t, time.Since(start), time.Minute)
				return
			}
			require.NoError(t, err)
		})
	}
}
