package forge

import (
	"context"

	"github.com/desklet-io/desklet/internal/gitops"
)

type Branches interface {
	PushDestination(ctx context.Context, repo, branch string) (gitops.Destination, error)
	Remote(ctx context.Context, repo, branch string) (gitops.Remote, error)
}

type RequestSpec struct {
	Repo  string
	Head  string
	Base  string
	Title string
	Body  string
}

func Request(ctx context.Context, f Forge, b Branches, s RequestSpec) (*PR, error) {
	head, err := b.PushDestination(ctx, s.Repo, s.Head)
	if err != nil {
		return nil, err
	}
	base, err := b.PushDestination(ctx, s.Repo, s.Base)
	if err != nil {
		return nil, err
	}
	if head.Remote != base.Remote {
		return nil, ErrTwoRemotes
	}

	remote, err := b.Remote(ctx, s.Repo, s.Head)
	if err != nil {
		return nil, err
	}

	pr, err := f.Find(ctx, remote.URL, head.Branch, base.Branch)
	if err != nil || pr != nil {
		return pr, err
	}
	return f.Open(ctx, remote.URL, Spec{Head: head.Branch, Base: base.Branch, Title: s.Title, Body: s.Body})
}
