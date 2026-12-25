package host

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

func guard(log *slog.Logger, what string, fn func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			log.Error("recovered from a crash", "in", what, "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("%s crashed: %v", what, v)
		}
	}()
	return fn()
}

func guarded(log *slog.Logger, what string, fn func()) func() {
	return func() {
		_ = guard(log, what, func() error {
			fn()
			return nil
		})
	}
}
