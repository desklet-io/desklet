package cli

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/desklet-io/desklet/internal/agentapi"
	"github.com/desklet-io/desklet/internal/share"
)

const receiveDirMode = 0o755

type ReceiveCommand struct {
	Output string      `short:"o" long:"output" value-name:"DIR" description:"save into this folder (default: the current one)"`
	Args   ReceiveArgs `positional-args:"yes"`

	CommonHandler
}

type ReceiveArgs struct {
	Code []string `positional-arg-name:"code|link" required:"1" description:"the 4-word share code or the share link"`
}

type receivedItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	SavedTo string `json:"savedTo,omitempty"`
}

type mappedError struct {
	message string
	api     *agentapi.APIError
}

func (e *mappedError) Error() string { return e.message }
func (e *mappedError) Unwrap() error { return e.api }

func (cmd *ReceiveCommand) Execute([]string) error {
	server, secret, what, err := cmd.secret()
	if err != nil {
		return err
	}
	dir, undo, err := cmd.dir()
	if err != nil {
		return err
	}

	sc := share.New(share.Opts{BaseURL: server, HTTP: cmd.HTTPClient()})
	red, err := sc.Redeem(cmd.Ctx, secret)
	if err != nil {
		undo()
		return mapShareError(err, what)
	}
	p := cmd.printer()
	out, err := cmd.saveAll(sc, secret, what, dir, red.Items)
	if p.json && (err == nil || len(out) > 0) {
		if perr := p.printJSON(struct {
			Items []receivedItem `json:"items"`
		}{out}); perr != nil {
			return perr
		}
	}
	return err
}

func (cmd *ReceiveCommand) saveAll(
	sc *share.Client, secret share.Secret, what, dir string, items []share.Item,
) ([]receivedItem, error) {
	p := cmd.printer()
	out := make([]receivedItem, 0, len(items))
	for _, it := range items {
		ri := receivedItem{ID: it.ID, Kind: it.Kind, Title: it.Title}
		var err error
		switch it.Kind {
		case agentapi.KindFile, agentapi.KindImage:
			if ri.SavedTo, err = cmd.saveFile(sc, secret, dir, it); err != nil {
				return out, mapShareError(err, what)
			}
		case agentapi.KindNote:
			if ri.SavedTo, err = uniqueIn(dir, protectName(safeName(it.Title, it.ID)+".md")); err != nil {
				return out, err
			}
			if err := saveTo(ri.SavedTo, false, strings.NewReader(it.Body)); err != nil {
				return out, err
			}
			cmd.markSaved(ri.SavedTo)
		case agentapi.KindLink:
			ri.URL = it.URL
		}
		out = append(out, ri)
		if p.json {
			continue
		}
		switch {
		case ri.SavedTo != "":
			_, err = fmt.Fprintf(p.out, "saved %s\n", ri.SavedTo)
		case ri.URL != "":
			_, err = fmt.Fprintf(p.out, "link %s\n", clean(ri.URL))
		}
		if err != nil {
			return out, fmt.Errorf("write stdout: %w", err)
		}
	}
	return out, nil
}

func (cmd *ReceiveCommand) secret() (server string, secret share.Secret, what string, err error) {
	arg := strings.Join(cmd.Args.Code, " ")
	if origin, token, ok := share.ParseLink(arg); ok && len(cmd.Args.Code) == 1 {
		if origin, err = cmd.linkServer(origin); err != nil {
			return "", share.Secret{}, "", err
		}
		return origin, share.Secret{Token: token}, "link", nil
	}
	code, err := share.Normalize(arg)
	if err != nil {
		return "", share.Secret{}, "", usageError("expected a 4-word share code or a share link")
	}
	if server, err = cmd.server(false); err != nil {
		return "", share.Secret{}, "", err
	}
	return shareServer(server), share.Secret{Code: code}, "code", nil
}

func (cmd *ReceiveCommand) linkServer(origin string) (string, error) {
	origin, err := normalizeServer(origin)
	if err != nil {
		return "", err
	}
	want, err := cmd.server(false)
	if err != nil {
		return "", err
	}

	u, err := url.Parse(origin)
	if err != nil {
		return "", fmt.Errorf("parse link server: %w", err)
	}
	switch {
	case origin == want || origin == shareServer(want):
		return shareServer(want), nil
	case agentapi.Loopback(u.Hostname()):
		return origin, nil
	}
	return "", usageError(
		"this link is for %s, not %s: receive it with --server=%s if you trust that server", origin, want, shellQuote(origin))
}

// desklet.io answers /api/share/* only on its share host
func shareServer(server string) string {
	if server == DefaultServer {
		return defaultShareServer
	}
	return server
}

// a bad folder fails before the share is opened, since every open counts toward the share's limit
func (cmd *ReceiveCommand) dir() (dir string, undo func(), err error) {
	if cmd.Output == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", nil, fmt.Errorf("get working dir: %w", err)
		}
		return wd, func() {}, nil
	}

	var missing []string
	for p := filepath.Clean(cmd.Output); filepath.Dir(p) != p; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		missing = append(missing, p)
	}
	if err := os.MkdirAll(cmd.Output, receiveDirMode); err != nil {
		return "", nil, fmt.Errorf("create %s: %w", cmd.Output, err)
	}
	undo = func() {
		for _, p := range missing {
			_ = os.Remove(p)
		}
	}
	return cmd.Output, undo, nil
}

func (cmd *ReceiveCommand) saveFile(sc *share.Client, secret share.Secret, dir string, it share.Item) (saved string, err error) {
	u, err := sc.ItemURL(cmd.Ctx, secret, it.ID)
	if err != nil {
		return "", err
	}
	body, err := sc.Open(cmd.Ctx, u, it.Size)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close download: %w", cerr)
		}
	}()
	dest, err := uniqueIn(dir, safeName(it.Title, it.ID))
	if err != nil {
		return "", err
	}
	if err := saveTo(dest, false, body); err != nil {
		return "", err
	}
	cmd.markSaved(dest)
	return dest, nil
}

func mapShareError(err error, what string) error {
	ae, ok := errors.AsType[*agentapi.APIError](err)
	switch {
	case !ok:
		return err
	case ae.Code == agentapi.CodeInvalidToken:
		return &mappedError{message: fmt.Sprintf("the %s is wrong or has expired", what), api: ae}
	case ae.Status == http.StatusTooManyRequests && ae.RetryAfter > 0:
		return &mappedError{
			message: fmt.Sprintf("too many attempts, try again in %d s", int(math.Ceil(ae.RetryAfter.Seconds()))),
			api:     ae,
		}
	case ae.Status == http.StatusTooManyRequests:
		return &mappedError{message: "too many attempts, try again later", api: ae}
	}
	return err
}
