package hoststate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_NextSessionStart(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		accepted time.Time
		corrupt  bool
		want     time.Time
	}{
		{name: "first start", want: now},
		{name: "clock stepped back far", accepted: now.Add(time.Hour), want: now.Add(time.Hour + time.Nanosecond)},
		{name: "corrupt file", corrupt: true, want: now},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			d, err := Open(filepath.Join(t.TempDir(), "host"))
			require.NoError(t, err)
			if !tc.accepted.IsZero() {
				require.NoError(t, d.AcceptSessionStart(tc.accepted))
			}
			if tc.corrupt {
				require.NoError(t, os.WriteFile(d.sessionPath(), []byte("{"), 0o600))
			}

			got, _ := d.NextSessionStart(now)
			assert.True(t, tc.want.Equal(got), "got %s", got)

			next, _ := d.NextSessionStart(now)
			assert.True(t, next.Equal(got), "a start the server never accepted must not move the next one")

			require.NoError(t, d.AcceptSessionStart(got))
			next, err = d.NextSessionStart(now)
			require.NoError(t, err)
			assert.True(t, next.After(got), "a restart at the same clock must sort above the accepted start")
		})
	}
}

func TestDir_AcceptSessionStart(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	d, err := Open(filepath.Join(t.TempDir(), "host"))
	require.NoError(t, err)

	require.NoError(t, d.AcceptSessionStart(now))
	require.NoError(t, d.AcceptSessionStart(now.Add(-time.Minute)))

	got, err := d.NextSessionStart(now.Add(-time.Hour))
	require.NoError(t, err)
	assert.True(t, now.Add(time.Nanosecond).Equal(got), "an older accepted start must not lower the floor")
}
