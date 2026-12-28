//go:build linux || darwin

package proc

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLeader_request_ended(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, last string
		done       bool
	}{
		{name: "the last line confirms an empty run", last: "left 0\nexit 0\n", done: true},
		{name: "a process is left", last: "left 1\nexit 0\n"},
		{name: "it ended without a word"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmdR, cmdW, err := os.Pipe()
			require.NoError(t, err)
			defer cmdW.Close()
			require.NoError(t, cmdR.Close())
			replyR, replyW, err := os.Pipe()
			require.NoError(t, err)

			l := newLeader(cmdW, replyR)
			time.AfterFunc(20*time.Millisecond, func() {
				_, _ = replyW.WriteString(tt.last)
				_ = replyW.Close()
			})

			_, err = l.request("term", "ok")

			require.Error(t, err)
			assert.Equal(t, tt.done, ignoreDone(err) == nil, "only a confirmed empty run counts as stopped: %v", err)
			assert.Equal(t, !tt.done, l.broken.Load())
		})
	}
}
