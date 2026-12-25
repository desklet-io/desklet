package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/jessevdk/go-flags"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommon_confirm(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		yes      bool
		terminal bool
		input    string
		err      string
		flagsErr bool
	}{
		{name: "--yes without a terminal", yes: true},
		{name: "no terminal", err: "no terminal to ask on: run `desklet x --yes`", flagsErr: true},
		{name: "yes typed", terminal: true, input: " YES \n"},
		{name: "no typed", terminal: true, input: "no\n", err: "stays: type yes to allow"},
		{name: "no answer", terminal: true, err: "stays: no answer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			c := Common{Ctx: t.Context(), Stdin: strings.NewReader(tc.input), Stderr: &stderr}
			c.seams.terminal = func() bool { return tc.terminal }

			err := c.confirm(confirmation{yes: tc.yes, text: "Allow it?",
				retryCmd: "desklet x --yes", refused: "stays", action: "allow"})
			if tc.err == "" {
				require.NoError(t, err)
				assert.Contains(t, stderr.String(), "Allow it?")
				return
			}

			require.EqualError(t, err, tc.err)
			fe, ok := errors.AsType[*flags.Error](err)
			assert.Equal(t, tc.flagsErr, ok, "only a missing terminal is a usage error that exits 2")
			if ok {
				assert.Equal(t, flags.ErrRequired, fe.Type)
			}
		})
	}
}
