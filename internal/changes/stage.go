package changes

import (
	"context"
	"os"
	"path/filepath"
)

func (p *Private) Stage(ctx context.Context, from, to string, list []Change) (unstaged []string) {
	src := p.g.verified(p.store)
	dst := *p.g
	dst.objects, dst.repo, dst.alts = "", "", nil
	dst.index = filepath.Join(p.g.gitDir, "index")

	for _, c := range list {
		patch, err := src.run(ctx, nil, "diff-tree", "-p", "--binary", "--full-index", "--no-renames", from, to,
			"--", ":(literal)"+c.Path)
		if err == nil && len(patch) > 0 {
			_, err = dst.run(ctx, patch, "apply", "--cached", "--whitespace=nowarn", "-")
		}
		if err != nil || len(patch) == 0 {
			unstaged = append(unstaged, c.Path)
		}
	}
	return unstaged
}

func (p *Private) IndexBusy() bool {
	_, err := os.Stat(filepath.Join(p.g.gitDir, "index.lock"))
	return err == nil
}
