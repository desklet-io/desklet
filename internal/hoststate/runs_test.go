package hoststate

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDir_SaveRun(t *testing.T) {
	t.Parallel()

	d, err := Open(t.TempDir())
	require.NoError(t, err)

	started := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	second := Run{Run: "run_2", HostID: "hst_1", StartSeq: 7, Task: "tsk_2", Runtime: "codex", StartedAt: started}
	first := Run{
		Run: "run_1", HostID: "hst_1", StartSeq: 3, Task: "tsk_1", Agent: "agt_1", Folder: "fld_1",
		Cwd: "/w/.desklet/worktrees/tsk_1", Worktree: "/w/.desklet/worktrees/tsk_1", Branch: "desklet/fix-1",
		Runtime: "claude", PID: 42, PGID: 42, Start: 123456, SessionID: "ses_1", StartedAt: started,
	}
	require.NoError(t, d.SaveRun(second))
	require.NoError(t, d.SaveRun(first))

	runs, err := d.Runs()
	require.NoError(t, err)
	assert.Equal(t, []Run{first, second}, runs)

	require.NoError(t, d.DeleteRun("run_1"))
	require.NoError(t, d.DeleteRun("run_1"))
	runs, err = d.Runs()
	require.NoError(t, err)
	assert.Equal(t, []Run{second}, runs)

	require.NoError(t, os.WriteFile(filepath.Join(d.Root(), "runs", "run_3.json"), []byte(`{"run":"ru`), 0o600))
	runs, err = d.Runs()
	require.NoError(t, err)
	assert.Equal(t, []Run{{Run: "run_3"}, second}, runs, "a truncated record is still reported by its file name")

	require.Error(t, d.SaveRun(Run{Run: "../x"}))
}
