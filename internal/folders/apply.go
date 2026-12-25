package folders

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/gitops"
)

const (
	ApplyApplied  = "applied"
	ApplyConflict = "conflict"
	ApplyFailed   = "failed"

	maxApplyFiles = 50

	TextUnavailable = "The changes in the copy could not be compared, so they cannot be applied."
	TextTampered    = "The copy's files do not match what git stored."
	TextChanged     = "The copy changed after the review."
	textOldGit      = "Update git to %d.%d or newer to apply changes."
	TextTooLarge    = "The folder has too many new files to apply the changes."
	TextSparse      = "The folder is a sparse checkout, so the changes cannot be applied."
	textForbidden   = "The changes touch %s, which Desklet never applies."
	textNotWritten  = "A file could not be written, so nothing was applied: %v"
	textNotRestored = "A file could not be written, and the folder could not be put back as it was: %v"
	textMismatch    = "A file did not match the reviewed version after it was written, so nothing was applied."
)

type ApplyOpts struct {
	Repo     string
	Copy     string
	Base     changes.Commit
	Reviewed string
	Tampered bool
	Store    string
	// holds Base when it is a snapshot that never entered the repository
	BaseStore string
}

type ApplyResult struct {
	State      string
	Files      []string
	Error      string
	Unrestored bool
	Staged     bool
	Unstaged   []string
}

func Apply(ctx context.Context, o ApplyOpts) ApplyResult {
	res, err := apply(ctx, o)
	switch {
	case errors.Is(err, changes.ErrTooLarge):
		return failed(TextTooLarge)
	case errors.Is(err, changes.ErrSparse):
		return failed(TextSparse)
	case err != nil:
		return ApplyResult{State: ApplyFailed, Error: err.Error()}
	}
	return res
}

func apply(ctx context.Context, o ApplyOpts) (ApplyResult, error) {
	switch {
	case o.Reviewed == "":
		return failed(TextUnavailable), nil
	case o.Tampered:
		return failed(TextTampered), nil
	}
	if ok, err := gitSupported(ctx); err != nil || !ok {
		return failed(fmt.Sprintf(textOldGit, gitops.MinMajor, gitops.MinMinor)), err
	}

	cp, err := changes.OpenPrivate(ctx, o.Copy, o.Store, o.Base.Tree, o.BaseStore)
	if err != nil {
		return ApplyResult{}, err
	}
	theirs, err := cp.Snapshot(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	if theirs != o.Reviewed {
		return failed(TextChanged), nil
	}

	folder, err := changes.OpenPrivate(ctx, o.Repo, o.Store, o.Base.Tree, o.BaseStore)
	if err != nil {
		return ApplyResult{}, err
	}
	ours, err := folder.Snapshot(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	if bad, err := folder.Verify(ctx, o.Base, theirs, ours); err != nil || len(bad) > 0 {
		return failed(TextTampered), err
	}

	agent, err := folder.Diff(ctx, o.Base.Tree, theirs)
	if err != nil {
		return ApplyResult{}, err
	}
	if p := changes.Forbidden(agent); p != "" {
		return failed(fmt.Sprintf(textForbidden, p)), nil
	}

	result, conflicts, err := merge(ctx, folder, o.Base.Commit, ours, theirs)
	if err != nil || len(conflicts) > 0 {
		return conflict(conflicts), err
	}

	writes, err := folder.Diff(ctx, ours, result)
	if err != nil {
		return ApplyResult{}, err
	}
	if in := changes.Obstacles(o.Repo, writes); len(in) > 0 {
		return conflict(in), nil
	}
	if in, err := editedSince(ctx, folder, ours, writes); err != nil || len(in) > 0 {
		return conflict(in), err
	}
	if text, restored := write(ctx, folder, writes); text != "" {
		res := failed(text)
		res.Unrestored = !restored
		return res, nil
	}

	unstaged := folder.Stage(ctx, o.Base.Tree, theirs, agent)
	if len(unstaged) > maxApplyFiles || (len(unstaged) == len(agent) && folder.IndexBusy()) {
		return ApplyResult{State: ApplyApplied}, nil
	}
	return ApplyResult{State: ApplyApplied, Staged: true, Unstaged: unstaged}, nil
}

func merge(ctx context.Context, p *changes.Private, base, ours, theirs string) (tree string, conflicts []string,
	err error) {
	m, err := p.Commit(ctx, ours, base)
	if err != nil {
		return "", nil, err
	}
	c, err := p.Commit(ctx, theirs, base)
	if err != nil {
		return "", nil, err
	}
	return p.Merge(ctx, base, m, c)
}

// editedSince lists the paths the result writes that the person changed while the apply was being worked out
func editedSince(ctx context.Context, p *changes.Private, ours string, writes []changes.Change) ([]string, error) {
	now, err := p.Snapshot(ctx)
	if err != nil || now == ours {
		return nil, err
	}
	if err := p.Keep(ctx, ours, now); err != nil {
		return nil, err
	}
	edited, err := p.Diff(ctx, ours, now)
	if err != nil {
		return nil, err
	}

	touched := map[string]bool{}
	for _, c := range writes {
		touched[c.Path] = true
	}
	var in []string
	for _, c := range edited {
		if touched[c.Path] {
			in = append(in, c.Path)
		}
	}
	return in, nil
}

func write(ctx context.Context, p *changes.Private, list []changes.Change) (string, bool) {
	err := p.Write(ctx, list)
	var we *changes.WriteError
	switch {
	case err == nil:
		return "", true
	case errors.As(err, &we) && !we.Restored:
		return fmt.Sprintf(textNotRestored, we.Err), false
	case errors.Is(err, changes.ErrNotWritten):
		return textMismatch, true
	}
	return fmt.Sprintf(textNotWritten, err), true
}

func gitSupported(ctx context.Context) (bool, error) {
	out, err := runGit(ctx, nil, []string{"version"})
	if err != nil {
		return false, err
	}

	fields := strings.Fields(out)
	return len(fields) >= 3 && gitops.Supported(fields[2]), nil
}

func failed(text string) ApplyResult {
	return ApplyResult{State: ApplyFailed, Error: text}
}

func conflict(files []string) ApplyResult {
	return ApplyResult{State: ApplyConflict, Files: files[:min(len(files), maxApplyFiles)]}
}
