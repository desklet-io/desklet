package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestManCommand_Execute(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "1795003200")

	var stdout bytes.Buffer
	cmd := &ManCommand{}
	cmd.SetCommon(Common{Ctx: t.Context(), Stdout: &stdout, Stderr: &bytes.Buffer{}})
	require.NoError(t, cmd.Execute(nil))

	page := stdout.String()
	assert.Regexp(t, `^\.TH desklet 1 "18 November 2026"\n`, page)
	assert.Contains(t, page, "\n.SS ls\n")
	assert.NotContains(t, page, ".SS man")
	assert.NotContains(t, page, "sandbox-init")
	assert.Contains(t, page, `\fBdesklet help <command>\fP shows`)
}
