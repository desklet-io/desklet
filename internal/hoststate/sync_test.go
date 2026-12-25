package hoststate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync_End(t *testing.T) {
	t.Parallel()

	var s Sync
	for i := range 600 {
		s.End(fmt.Sprintf("run_%d", i))
	}
	s.End("run_599")

	require.Len(t, s.Ended, 500)
	assert.Equal(t, "run_100", s.Ended[0])
	assert.Equal(t, "run_599", s.Ended[499])
	assert.False(t, s.IsEnded("run_99"))
	assert.True(t, s.IsEnded("run_100"))
}
