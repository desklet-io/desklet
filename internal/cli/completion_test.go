package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompletionCommand_Execute(t *testing.T) {
	t.Parallel()
	registration := map[string]string{
		"bash":       "complete -o default -F _desklet desklet",
		"zsh":        "#compdef desklet",
		"fish":       "complete -c desklet",
		"powershell": "Register-ArgumentCompleter -Native -CommandName desklet",
	}
	for shell, line := range registration {
		outputs := make([]string, 0, 2)
		for _, json := range []bool{false, true} {
			var stdout, stderr bytes.Buffer
			c := &Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr, JSON: json}
			require.Equal(t, 0, run(c, []string{"completion", shell}), stderr.String())
			assert.Contains(t, stdout.String(), "GO_FLAGS_COMPLETION", shell)
			assert.Contains(t, stdout.String(), line, shell)
			outputs = append(outputs, stdout.String())
		}
		assert.Equal(t, outputs[0], outputs[1], "%s: JSON mode prints the same raw script", shell)
	}

	var stdout, stderr bytes.Buffer
	c := &Common{Ctx: t.Context(), Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}
	assert.Equal(t, 2, run(c, []string{"completion", "tcsh"}))
	assert.Contains(t, stderr.String(), "invalid shell")
	assert.Empty(t, stdout.String())
}
