package host

import (
	"context"
	"log/slog"
	"reflect"
	"time"

	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const ghStatusTimeout = 15 * time.Second

func gitTools(ctx context.Context, g *gitops.Git, f forge.Forge) (git *hostapi.GitState, gh string) {
	if v, err := g.Version(ctx); err == nil {
		git = &hostapi.GitState{Version: v}
	}

	ctx, cancel := context.WithTimeout(ctx, ghStatusTimeout)
	defer cancel()
	return git, string(f.Status(ctx))
}

func copyGit(ctx context.Context, g *gitops.Git, repo, baseBranch string, log *slog.Logger) *hostapi.RunGit {
	list, err := g.Branches(ctx, repo)
	if err != nil {
		log.Warn("could not read the folder's branches", "err", err)
		return nil
	}

	remote, err := g.Remote(ctx, repo, list.Head)
	if err != nil {
		log.Warn("could not read the folder's remote", "err", err)
		return nil
	}

	if list.Names == nil {
		list.Names = []string{}
	}
	_, err = forge.Repository(remote.URL)
	return &hostapi.RunGit{Branches: list.Names, Tips: list.Tips, Head: list.Head, BaseBranch: baseBranch,
		Remote: hostapi.GitRemote{Name: remote.Name, GitHub: err == nil}}
}

func folderBranches(ctx context.Context, g *gitops.Git, list []hoststate.Folder, log *slog.Logger) map[string]*hostapi.Branches {
	out := map[string]*hostapi.Branches{}
	for _, f := range list {
		if !f.Copies() {
			continue
		}

		b, err := g.Branches(ctx, f.Path)
		if err != nil {
			log.Warn("could not read the folder's branches", "folder", f.Label, "err", err)
			continue
		}
		if b.Names == nil {
			b.Names = []string{}
		}
		out[f.Path] = &hostapi.Branches{Names: b.Names, Head: b.Head, Default: b.Default}
	}
	return out
}

func (c *connector) wakeBranches() {
	select {
	case c.branchWake <- struct{}{}:
	default:
	}
}

func (c *connector) checkBranches(ctx context.Context) {
	cfg, err := c.dir.LoadConfig()
	if err != nil {
		c.log.Warn("could not read the config", "err", err)
		return
	}

	now := folderBranches(ctx, c.sup.opts.Git, cfg.Folders, c.log)
	git, gh := gitTools(ctx, c.sup.opts.Git, c.sup.opts.Forge)
	c.mu.Lock()
	same := reflect.DeepEqual(now, c.branches) && reflect.DeepEqual(git, c.git) && gh == c.gh
	c.mu.Unlock()
	if !same {
		c.markStale()
	}
}
