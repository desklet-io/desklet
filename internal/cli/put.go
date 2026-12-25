package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/agentapi"
)

const (
	mimeSniffLen    = 512
	maxSummaryRunes = 200
)

type PutCommand struct {
	Desk      string  `long:"desk" description:"desk id or name (default: the inbox)"`
	Title     string  `long:"title" description:"title of a link"`
	VersionOf string  `long:"version-of" value-name:"ITEM" description:"add as a new version of this item (itm_…)"`
	Summary   string  `long:"summary" description:"with --version-of: what changed and why, in one line (at most 200 characters)"`
	ReplyTo   string  `long:"reply-to" value-name:"ITEM" description:"add as a reply to this item (itm_…)"`
	Args      PutArgs `positional-args:"yes" required:"yes"`

	CommonHandler
}

type PutArgs struct {
	Sources []string `positional-arg-name:"path|url" required:"1" description:"files to upload or http(s) links to add"`
}

type putSource struct {
	arg  string
	link bool
	size int64
	mime string
}

type itemsView struct {
	Items []agentapi.Item `json:"items"`
}

func (cmd *PutCommand) Execute([]string) error {
	sources, err := cmd.sources()
	if err != nil {
		return err
	}
	api, err := cmd.api()
	if err != nil {
		return err
	}
	var deskID string
	if cmd.Desk != "" {
		if deskID, err = resolveDesk(cmd.Ctx, api, cmd.Desk); err != nil {
			return err
		}
	}
	items := make([]agentapi.Item, 0, len(sources))
	var putErr error
	for _, src := range sources {
		it, err := cmd.put(api, deskID, src)
		if err != nil {
			putErr = fmt.Errorf("put %s: %w", src.arg, err)
			break
		}
		items = append(items, it)
	}
	if len(items) > 0 || putErr == nil {
		if err := printAdded(cmd.printer(), itemsView{Items: items}, items); err != nil {
			return err
		}
	}
	return putErr
}

func (cmd *PutCommand) sources() ([]putSource, error) {
	args := cmd.Args.Sources
	if err := checkSummary(cmd.Summary, cmd.VersionOf); err != nil {
		return nil, err
	}
	if cmd.VersionOf != "" && len(args) > 1 {
		return nil, usageError("--version-of takes a single path or url")
	}
	if cmd.Title != "" && (len(args) > 1 || !isLink(args[0])) {
		return nil, usageError("--title only goes with a single link")
	}
	out := make([]putSource, 0, len(args))
	for _, arg := range args {
		if isLink(arg) {
			out = append(out, putSource{arg: arg, link: true})
			continue
		}
		if err := checkSymlink(arg); err != nil {
			return nil, fmt.Errorf("put %s: %w", arg, err)
		}

		fi, err := os.Stat(arg)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, usageError("put %s: no such file", arg)
		case err != nil:
			return nil, fmt.Errorf("put %s: %w", arg, err)
		case fi.IsDir():
			return nil, usageError("put %s: a folder; put uploads files", arg)
		case fi.Size() == 0:
			return nil, fmt.Errorf("put %s: the file is empty", arg)
		}
		m, err := detectMIME(arg)
		if err != nil {
			return nil, fmt.Errorf("put %s: %w", arg, err)
		}
		out = append(out, putSource{arg: arg, size: fi.Size(), mime: m})
	}
	return out, nil
}

var errLinkOutside = errors.New("a symlink to a file outside the current folder: put the file by its own path")

func checkSymlink(path string) error {
	link, junction := linked(path)
	if junction {
		return errLinkOutside
	}
	if !link {
		return nil
	}
	return insideWD(path)
}

// filepath.EvalSymlinks does not follow a Windows junction, so a path through one cannot be checked and is refused
func linkKind(path string) (link, junction bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return false, false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return true, false
	}
	if fi.Mode()&os.ModeIrregular == 0 {
		return false, false
	}
	_, err = os.Readlink(path)
	return err == nil, err == nil
}

func linked(path string) (link, junction bool) {
	if link, junction = linkKind(path); link {
		return link, junction
	}
	if link, junction = linkedBeforeUp(path); link {
		return link, junction
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return false, false
	}
	wd, err := os.Getwd()
	if err != nil {
		return false, false
	}
	rel, err := filepath.Rel(wd, filepath.Dir(abs))
	if err != nil || !filepath.IsLocal(rel) {
		return false, false
	}

	dir := wd
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		if link, junction = linkKind(dir); link {
			return link, junction
		}
	}
	return false, false
}

// filepath.Abs drops "..", while the system follows a linked folder before it
func linkedBeforeUp(path string) (link, junction bool) {
	parts := strings.Split(filepath.ToSlash(path), "/")
	up := 0
	for i, part := range parts {
		if part == ".." {
			up = i
		}
	}

	for j := 1; j <= up; j++ {
		prefix := filepath.FromSlash(strings.Join(parts[:j], "/"))
		if prefix == "" {
			continue
		}
		if link, junction = linkKind(prefix); link {
			return link, junction
		}
	}
	return false, false
}

func insideWD(path string) error {
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		path = wd + string(filepath.Separator) + path
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	wd, err = filepath.EvalSymlinks(wd)
	if err != nil {
		return err
	}

	rel, err := filepath.Rel(wd, target)
	if err != nil || !filepath.IsLocal(rel) {
		return errLinkOutside
	}
	return nil
}

func (cmd *PutCommand) put(api *agentapi.Client, deskID string, src putSource) (agentapi.Item, error) {
	if src.link {
		return api.CreateItem(cmd.Ctx, agentapi.CreateItemReq{
			DeskID: deskID, Kind: agentapi.KindLink, Title: cmd.Title, URL: src.arg, VersionOf: cmd.VersionOf, Summary: cmd.Summary,
			InReplyTo: cmd.ReplyTo,
		})
	}
	f, err := os.Open(src.arg)
	if err != nil {
		return agentapi.Item{}, err
	}
	defer f.Close()
	return api.Upload(cmd.Ctx, agentapi.UploadReq{
		DeskID: deskID, Filename: filepath.Base(src.arg), Size: src.size, MIME: src.mime,
		VersionOf: cmd.VersionOf, Summary: cmd.Summary, InReplyTo: cmd.ReplyTo,
	}, f)
}

func checkSummary(summary, versionOf string) error {
	switch {
	case summary == "":
		return nil
	case versionOf == "":
		return usageError("--summary only goes with --version-of")
	case utf8.RuneCountInString(strings.TrimSpace(summary)) > maxSummaryRunes:
		return usageError("--summary is longer than %d characters", maxSummaryRunes)
	}
	return nil
}

func isLink(arg string) bool {
	lower := strings.ToLower(arg)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func detectMIME(path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if m := builtinMIME(ext); m != "" {
		return m, nil
	}
	if m, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil {
		return m, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, mimeSniffLen)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read file: %w", err)
	}
	m, _, _ := mime.ParseMediaType(http.DetectContentType(buf[:n]))
	return m, nil
}

func builtinMIME(ext string) string {
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	case ".avif":
		return "image/avif"
	case ".pdf":
		return "application/pdf"
	case ".md":
		return "text/markdown"
	case ".txt":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".zip":
		return "application/zip"
	}
	return ""
}

func printAdded(p printer, jsonView any, items []agentapi.Item) error {
	if p.json {
		return p.printJSON(jsonView)
	}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		title := it.Title
		if title == "" && it.URL != nil {
			title = *it.URL
		}
		rows = append(rows, []string{it.ID, it.Kind, truncateCell(clean(title)), it.DeskID})
	}
	return p.table([]string{"ID", "KIND", "TITLE", "DESK"}, rows)
}
