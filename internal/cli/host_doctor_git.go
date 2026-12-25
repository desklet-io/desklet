package cli

import (
	"context"
	"fmt"
	"runtime"
	"strings"

	"github.com/desklet-io/desklet/internal/forge"
	"github.com/desklet-io/desklet/internal/gitops"
	"github.com/desklet-io/desklet/internal/hoststate"
)

type gitView struct {
	Version string        `json:"version"`
	GH      forge.State   `json:"gh"`
	SignIn  gitops.SignIn `json:"signIn"`
	NoLFS   []string      `json:"noLfs"`
}

func (c Common) gitFacts(ctx context.Context, list []hoststate.Folder) gitView {
	if c.seams.gitFacts != nil {
		return c.seams.gitFacts(ctx, list)
	}

	g := gitops.New(gitops.Opts{})
	v := gitView{NoLFS: []string{}}
	if version, err := g.Version(ctx); err == nil {
		v.Version = version
	}
	f := c.seams.forge
	if f == nil {
		f = forge.NewGitHub(forge.GitHubOpts{})
	}
	v.GH = f.Status(ctx)
	v.SignIn = g.SignIn(ctx, gitops.ServiceSSHAuthSock(ctx))

	if _, err := gitops.Program("git-lfs"); err == nil {
		return v
	}
	for _, fl := range list {
		if fl.Git && g.UsesLFS(ctx, fl.Path) {
			v.NoLFS = append(v.NoLFS, fl.Label)
		}
	}
	return v
}

func gitProblems(v gitView, git bool) []problemView {
	var out []problemView
	switch {
	case v.Version == "":
		out = append(out, problemView{Problem: "git is not installed",
			Fix: fmt.Sprintf("install git %d.%d or newer to run agents in git folders", gitops.MinMajor, gitops.MinMinor)})
	case !gitops.Supported(v.Version):
		out = append(out, problemView{Problem: fmt.Sprintf("git %s is older than %d.%d", v.Version, gitops.MinMajor,
			gitops.MinMinor), Fix: "update git to run agents in git folders"})
	}
	if !git {
		return out
	}

	switch v.GH {
	case forge.StateMissing:
		out = append(out, problemView{Problem: "GitHub CLI (gh) is not installed",
			Fix: "install it and run `gh auth login` to open pull requests"})
	case forge.StateSignedOut:
		out = append(out, problemView{Problem: "GitHub CLI (gh) is not signed in", Fix: "run `gh auth login`"})
	}

	if v.SignIn.Agent != gitops.AgentReady && !v.SignIn.Helper {
		out = append(out, problemView{Problem: "the service sees " + agentWords(v.SignIn.Agent) +
			" and no credential helper, so pushes cannot sign in",
			Fix: signInFix(runtime.GOOS)})
	}

	for _, label := range v.NoLFS {
		out = append(out, problemView{Problem: label + " uses Git LFS and git-lfs is not installed", Fix: "install git-lfs"})
	}
	return out
}

func signInFix(goos string) string {
	fix := "add your key with `ssh-add`, or set a git credential helper"
	if goos == "linux" {
		return fix + "; if your terminal has an agent, run `systemctl --user import-environment SSH_AUTH_SOCK` after each login"
	}
	return fix
}

func gitLine(v gitView) string {
	parts := []string{"not installed"}
	if v.Version != "" {
		parts = []string{v.Version}
	}

	switch v.GH {
	case forge.StateReady:
		parts = append(parts, "GitHub CLI signed in")
	case forge.StateSignedOut:
		parts = append(parts, "GitHub CLI signed out")
	default:
		parts = append(parts, "no GitHub CLI")
	}

	parts = append(parts, agentWords(v.SignIn.Agent))
	if v.SignIn.Helper {
		return strings.Join(append(parts, "a credential helper"), ", ")
	}
	return strings.Join(append(parts, "no credential helper"), ", ")
}

func agentWords(s gitops.AgentState) string {
	switch s {
	case gitops.AgentReady:
		return "an ssh agent with keys"
	case gitops.AgentNoKeys:
		return "an ssh agent with no keys"
	case gitops.AgentUnreachable:
		return "an ssh agent that does not answer"
	}
	return "no ssh agent"
}
