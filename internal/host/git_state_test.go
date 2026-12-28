package host

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/desklet-io/desklet/internal/folders/gittest"
	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hostapi"
	"github.com/desklet-io/desklet/internal/hoststate"
)

type fakeForge struct{ state forge.State }

func (f fakeForge) Status(context.Context) forge.State { return f.state }

func (fakeForge) Find(context.Context, string, string, string) (*forge.PR, error) { return nil, nil }

func (fakeForge) Open(context.Context, string, forge.Spec) (*forge.PR, error) {
	return nil, forge.ErrMissing
}

func (fakeForge) View(context.Context, string, int) (*forge.PRView, error) {
	return nil, forge.ErrMissing
}

func (fakeForge) FailedLog(context.Context, string, int64) (string, error) {
	return "", forge.ErrMissing
}

func TestRunner_copyGit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		copies bool
		remote string
		github bool
	}{
		{name: "a copy run names the folder's branches, tips and GitHub remote", copies: true,
			remote: "git@github.com:octo/site.git", github: true},
		{name: "a copy run without a remote still lists the branches", copies: true},
		{name: "a run in the folder itself carries no git field"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			s, _ := newHoldSupervisor(t, h, tc.copies)
			gittest.Run(t, h.repo, "branch", "feature/a")
			if tc.remote != "" {
				gittest.Run(t, h.repo, "remote", "add", "origin", tc.remote)
			}

			run, _ := changedRun(t, h, s)
			got := h.srv.Run(run).Git
			if !tc.copies {
				assert.Nil(t, got, "only a copy can be delivered, so only its changes carry branches")
				return
			}

			require.NotNil(t, got)
			assert.ElementsMatch(t, []string{"master", "feature/a"}, got.Branches)
			assert.Equal(t, "master", got.Head)
			assert.Equal(t, gittest.Run(t, h.repo, "rev-parse", "feature/a"), got.Tips["feature/a"],
				"a merge-only delivery checks the source still sits at this tip")
			assert.Equal(t, tc.github, got.Remote.GitHub)
			if tc.remote != "" {
				assert.Equal(t, "origin", got.Remote.Name)
			}
		})
	}
}

func TestConnector_checkBranches(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo, plain := gittest.Repo(t, true), filepath.Join(t.TempDir(), "plain")
	require.NoError(t, os.Mkdir(plain, 0o755))
	dir, err := hoststate.Open(t.TempDir())
	require.NoError(t, err)
	_, err = dir.UpdateConfig(ctx, func(c *hoststate.Config) error {
		c.Folders = []hoststate.Folder{{Path: repo, Label: "repo", Git: true}, {Path: plain, Label: "plain"},
			{Path: filepath.Join(t.TempDir(), "gone"), Label: "Desklet", InPlace: true, Own: true}}
		return nil
	})
	require.NoError(t, err)

	g := gitops.New(gitops.Opts{})
	sup := &Supervisor{opts: SupervisorOpts{Git: g, Forge: fakeForge{state: forge.StateSignedOut}}}
	c := &connector{dir: dir, log: slog.New(slog.DiscardHandler), sup: sup}
	cfg, err := dir.LoadConfig()
	require.NoError(t, err)
	c.folders = folderPaths(presentFolders(cfg.Folders))
	assert.Len(t, c.folders, 3, "the own folder is listed also when it is gone, since a run makes it again")
	c.branches = folderBranches(ctx, g, cfg.Folders, c.log)
	c.git, c.gh = gitTools(ctx, g, sup.opts.Forge)
	assert.Equal(t, map[string]*hostapi.Branches{repo: {Names: []string{"master"}, Head: "master"}}, c.branches,
		"only a folder with copies can be delivered to, so only it lists branches")

	c.checkBranches(ctx)
	assert.Zero(t, c.staleGen, "an unchanged list is not reported again")

	gittest.Run(t, repo, "checkout", "-q", "-b", "feature")
	c.checkBranches(ctx)
	assert.Equal(t, 1, c.staleGen, "a new branch or another head is reported")

	c.branches = folderBranches(ctx, g, cfg.Folders, c.log)
	sup.opts.Forge = fakeForge{state: forge.StateReady}
	c.checkBranches(ctx)
	assert.Equal(t, 2, c.staleGen, "a GitHub CLI sign-in is reported, so pull requests open without a restart")

	_, c.gh = gitTools(ctx, g, sup.opts.Forge)
	require.NoError(t, os.Remove(plain))
	c.checkBranches(ctx)
	assert.Equal(t, 3, c.staleGen, "a folder deleted from the disk is reported, so its agents move")
	assert.NotContains(t, folderPaths(presentFolders(cfg.Folders)), plain)
}
