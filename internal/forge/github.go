package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/desklet-io/desklet/internal/changes"
	"github.com/desklet-io/desklet/internal/gitops"
)

const (
	defaultTimeout = time.Minute
	statusTTL      = 10 * time.Minute
	notReadyTTL    = time.Minute
	maxStderr      = 300
)

type GitHubOpts struct {
	Timeout time.Duration
	Now     func() time.Time
}

type GitHub struct {
	timeout time.Duration
	now     func() time.Time

	mu      sync.Mutex
	state   State
	checked time.Time
}

func NewGitHub(o GitHubOpts) *GitHub {
	g := &GitHub{timeout: o.Timeout, now: o.Now}
	if g.timeout <= 0 {
		g.timeout = defaultTimeout
	}
	if g.now == nil {
		g.now = time.Now
	}
	return g
}

func (g *GitHub) Status(ctx context.Context) State {
	g.mu.Lock()
	defer g.mu.Unlock()

	ttl := statusTTL
	if g.state != StateReady {
		ttl = notReadyTTL
	}
	if g.state != "" && g.now().Sub(g.checked) < ttl {
		return g.state
	}

	state := StateReady
	_, err := g.gh(ctx, "auth", "status", "--hostname", "github.com")
	switch {
	case errors.Is(err, ErrMissing):
		state = StateMissing
	case err != nil:
		state = StateSignedOut
	}
	if ctx.Err() != nil {
		return state
	}

	g.state, g.checked = state, g.now()
	return state
}

func (g *GitHub) Find(ctx context.Context, remote, head, base string) (*PR, error) {
	repo, err := Repository(remote)
	if err != nil {
		return nil, err
	}

	out, err := g.gh(ctx, "pr", "list", "--repo", repo, "--head="+head, "--base="+base, "--state", "open",
		"--json", "url,number", "--limit", "1")
	if err != nil {
		return nil, err
	}

	var prs []PR
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return nil, fmt.Errorf("read gh pr list: %w", err)
	}
	if len(prs) == 0 {
		return nil, nil //nolint:nilnil // none found is a normal answer, not an error
	}
	return &prs[0], nil
}

func (g *GitHub) Open(ctx context.Context, remote string, s Spec) (*PR, error) {
	repo, err := Repository(remote)
	if err != nil {
		return nil, err
	}

	body, err := writeBody(s.Body)
	if err != nil {
		return nil, err
	}
	defer os.Remove(body)

	out, err := g.gh(ctx, "pr", "create", "--repo", repo, "--head="+s.Head, "--base="+s.Base, "--title="+s.Title,
		"--body-file="+body)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(out, "\n")
	return parsePR(strings.TrimSpace(lines[len(lines)-1]))
}

const (
	prViewFields = "state,mergeable,reviewDecision,statusCheckRollup"
	MaxFailedLog = 8 << 10
)

const prNotesQuery = "query($owner: String!, $name: String!, $number: Int!) { repository(owner: $owner, name: $name) " +
	"{ pullRequest(number: $number) { reviews(last: 100) { nodes { id state body author { __typename login } } } " +
	"comments(last: 100) { nodes { id body author { __typename login } } } } } }"

func (g *GitHub) View(ctx context.Context, remote string, number int) (*PRView, error) {
	repo, err := Repository(remote)
	if err != nil {
		return nil, err
	}

	out, err := g.gh(ctx, "pr", "view", strconv.Itoa(number), "--repo", repo, "--json", prViewFields)
	if err != nil {
		return nil, err
	}

	var v PRView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return nil, fmt.Errorf("read gh pr view: %w", err)
	}

	if v.Reviews, v.Comments, err = g.notes(ctx, repo, number); err != nil {
		return nil, err
	}
	return &v, nil
}

type ghNotes struct {
	Nodes []struct {
		ID     string `json:"id"`
		State  string `json:"state"`
		Body   string `json:"body"`
		Author *struct {
			Kind  string `json:"__typename"`
			Login string `json:"login"`
		} `json:"author"`
	} `json:"nodes"`
}

// bots post previews, coverage, CI summaries and automated reviews on every push, which are not feedback to fix
func (n ghNotes) people() []PRNote {
	notes := []PRNote{}
	for _, c := range n.Nodes {
		if c.Author == nil || c.Author.Kind == "Bot" {
			continue
		}
		note := PRNote{ID: c.ID, State: c.State, Body: c.Body}
		note.Author.Login = c.Author.Login
		notes = append(notes, note)
	}
	return notes
}

func (g *GitHub) notes(ctx context.Context, repo string, number int) (reviews, comments []PRNote, err error) {
	owner, name, _ := strings.Cut(repo, "/")
	// -F would turn a numeric owner or name into a number, which String! refuses
	out, err := g.gh(ctx, "api", "graphql", "-f", "query="+prNotesQuery, "-f", "owner="+owner, "-f", "name="+name,
		"-F", "number="+strconv.Itoa(number))
	if err != nil {
		return nil, nil, err
	}

	var res struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					Reviews  ghNotes `json:"reviews"`
					Comments ghNotes `json:"comments"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return nil, nil, fmt.Errorf("read the pull request comments: %w", err)
	}

	pr := res.Data.Repository.PullRequest
	return pr.Reviews.people(), pr.Comments.people(), nil
}

func (g *GitHub) FailedLog(ctx context.Context, remote string, run int64) (string, error) {
	repo, err := Repository(remote)
	if err != nil {
		return "", err
	}

	out, err := g.gh(ctx, "run", "view", strconv.FormatInt(run, 10), "--repo", repo, "--log-failed")
	if err != nil {
		return "", err
	}
	if len(out) > MaxFailedLog {
		out = out[len(out)-MaxFailedLog:]
	}
	return strings.ToValidUTF8(out, ""), nil
}

func writeBody(text string) (string, error) {
	f, err := os.CreateTemp("", "desklet-pr-*.md")
	if err != nil {
		return "", fmt.Errorf("write the pull request body: %w", err)
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()           //nolint:gosec // the write error is the one reported
		os.Remove(f.Name()) //nolint:gosec // a leftover temp file is harmless
		return "", fmt.Errorf("write the pull request body: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name()) //nolint:gosec // a leftover temp file is harmless
		return "", fmt.Errorf("write the pull request body: %w", err)
	}
	return f.Name(), nil
}

func parsePR(raw string) (*PR, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("read gh pr create: %w", err)
	}

	_, num, ok := strings.Cut(u.Path, "/pull/")
	n, err := strconv.Atoi(strings.Trim(num, "/"))
	if !ok || err != nil || n <= 0 || u.Scheme != "https" {
		return nil, fmt.Errorf("read gh pr create: not a pull request URL")
	}
	return &PR{URL: raw, Number: n}, nil
}

// Repository maps a github.com remote URL in its https or ssh form to "owner/name"
func Repository(remote string) (string, error) {
	var path string
	if rest, ok := strings.CutPrefix(remote, "git@github.com:"); ok {
		path = rest
	} else {
		u, err := url.Parse(remote)
		if err != nil || (u.Scheme != "https" && u.Scheme != "ssh") || !strings.EqualFold(u.Hostname(), "github.com") {
			return "", ErrNotGitHub
		}
		path = u.Path
	}

	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	owner, name, ok := strings.Cut(path, "/")
	if !ok || !validName(owner) || !validName(name) {
		return "", ErrNotGitHub
	}
	return owner + "/" + name, nil
}

func validName(s string) bool {
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, "-") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r != '-' && r != '_' && r != '.' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}

func (g *GitHub) gh(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	gh, err := gitops.Program("gh")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrMissing, err)
	}

	cmd := exec.CommandContext(ctx, gh, args...)
	cmd.Env = append(changes.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1")
	cmd.WaitDelay = time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if r := []rune(msg); len(r) > maxStderr {
			msg = string(r[:maxStderr])
		}
		return "", fmt.Errorf("gh %s %s: %w: %s", args[0], args[1], err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}
