package acptest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

const staleBuild = 24 * time.Hour

var built = sync.OnceValues(func() (string, error) {
	removeStale()
	dir, err := os.MkdirTemp("", "fakeacp-")
	if err != nil {
		return "", err
	}

	bin := filepath.Join(dir, "fakeagent")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	pkg := "github.com/desklet-io/desklet/internal/acp/acptest/fakeagent"
	out, err := exec.Command("go", "build", "-o", bin, pkg).CombinedOutput()
	if err != nil {
		return "", &buildError{err: err, out: string(out)}
	}

	// Windows scans a new binary on its first start, which can outlast a test's 5-second version probe
	if out, err := exec.Command(bin, "--version").CombinedOutput(); err != nil {
		return "", &buildError{err: err, out: string(out)}
	}
	return bin, nil
})

// each test binary builds its own fake agent and has no hook to remove it on exit
func removeStale() {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), "fakeacp-*"))
	for _, d := range dirs {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() && time.Since(fi.ModTime()) > staleBuild {
			_ = os.RemoveAll(d)
		}
	}
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "build fakeagent: " + e.err.Error() + ": " + e.out }

func Build(t testing.TB) string {
	t.Helper()

	bin, err := built()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}
