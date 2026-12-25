package host

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/desklet-io/desklet/internal/hostapi"
)

const maxBackoff = 60 * time.Second

type backoff struct{ base, delay time.Duration }

func (b *backoff) next(err error) time.Duration {
	if b.delay == 0 {
		b.delay = b.base
	}
	wait := retryWait(b.delay, err)
	b.delay = min(b.delay*2, maxBackoff)
	return wait
}

func (b *backoff) reset() {
	b.delay = b.base
}

func retryWait(delay time.Duration, err error) time.Duration {
	var ae *hostapi.APIError
	if errors.As(err, &ae) && ae.RetryAfter > 0 {
		return min(ae.RetryAfter, maxBackoff)
	}
	return time.Duration(float64(delay) * (0.8 + 0.4*rand.Float64())) //nolint:gosec // jitter
}

func permanent(err error) bool {
	var ae *hostapi.APIError
	if errors.As(err, &ae) && ae.Class() != hostapi.RetryLater {
		return true
	}
	return isDisconnect(err) || mustStop(err)
}

func eventsRetry(err error) bool {
	var ae *hostapi.APIError
	return !errors.As(err, &ae) || ae.Class() == hostapi.RetryLater
}

func retryPost(ctx context.Context, base time.Duration, log *slog.Logger, post func(context.Context) error) error {
	b := backoff{base: base}
	for {
		err := post(ctx)
		if err == nil {
			return nil
		}
		if permanent(err) {
			return err
		}

		wait := b.next(err)
		log.Debug("retrying a post", "err", err, "wait", wait)
		if !sleep(ctx, wait) {
			return ctx.Err()
		}
	}
}
