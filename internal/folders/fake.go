//go:build fakeacp

package folders

import (
	"os"
	"path/filepath"
)

func allowedTrees() []string {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil
	}
	return []string{tmp}
}
