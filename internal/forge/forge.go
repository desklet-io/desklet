package forge

import (
	"context"
	"errors"
)

type State string

const (
	StateMissing   State = "missing"
	StateSignedOut State = "signed_out"
	StateReady     State = "ready"
)

var (
	ErrMissing    = errors.New("the forge's command-line tool is not installed")
	ErrNotGitHub  = errors.New("the remote is not on GitHub")
	ErrTwoRemotes = errors.New("pull requests between two remotes are not supported yet")
)

type PR struct {
	URL    string
	Number int
}

type Spec struct {
	Head  string
	Base  string
	Title string
	Body  string
}

// remote is the git remote URL; each implementation maps it to its own repository name
type Forge interface {
	Status(ctx context.Context) State
	Find(ctx context.Context, remote, head, base string) (*PR, error)
	Open(ctx context.Context, remote string, spec Spec) (*PR, error)
	View(ctx context.Context, remote string, number int) (*PRView, error)
	FailedLog(ctx context.Context, remote string, run int64) (string, error)
}

type PRView struct {
	State          string    `json:"state"`
	Mergeable      string    `json:"mergeable"`
	ReviewDecision string    `json:"reviewDecision"`
	Checks         []PRCheck `json:"statusCheckRollup"`
	Reviews        []PRNote  `json:"reviews"`
	Comments       []PRNote  `json:"comments"`
}

type PRCheck struct {
	Kind       string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
	DetailsURL string `json:"detailsUrl"`
}

type PRNote struct {
	ID     string `json:"id"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	State string `json:"state"`
	Body  string `json:"body"`
}
