package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/desklet-io/desklet/internal/folders"
	"github.com/desklet-io/desklet/internal/hoststate"
)

const (
	maxLabel     = 64
	maxPathBytes = 1024
)

type HostFolderAddCommand struct {
	Label   string             `long:"label" description:"a short name for the folder (default: its name)"`
	InPlace bool               `long:"in-place" description:"in a git folder: agents change the folder itself, not a separate copy"`
	Args    HostFolderPathArgs `positional-args:"yes"`

	CommonHandler
}

type HostFolderPathArgs struct {
	Path string `positional-arg-name:"path" required:"yes" description:"the folder"`
}

func (cmd *HostFolderAddCommand) Execute([]string) error {
	label := strings.TrimSpace(cmd.Label)
	if cmd.Label != "" && label == "" {
		return usageError("the label is empty")
	}
	if !validText(label) {
		return usageError("the label is not valid text")
	}
	if utf8.RuneCountInString(label) > maxLabel {
		return usageError("the label must be at most %d characters", maxLabel)
	}

	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}
	cfg, err := dir.LoadConfig()
	if err != nil {
		return err
	}

	rules := cmd.folderRules(dir)
	path, err := rules.Check(cmd.Args.Path, listedFolders(cfg))
	if err != nil {
		return err
	}
	if !validText(path) || len(path) > maxPathBytes {
		return fmt.Errorf("the path of %s must be valid text of at most %d bytes", cmd.Args.Path, maxPathBytes)
	}
	if strings.ContainsFunc(path, pathControl) {
		return fmt.Errorf("the path of %s has control or text direction characters, which Desklet refuses", cmd.Args.Path)
	}
	git, err := folders.Detect(cmd.Ctx, path)
	if err != nil {
		return err
	}
	if err := folders.CheckDesklet(path); err != nil {
		return fmt.Errorf("cannot add %s: %w", cmd.Args.Path, err)
	}

	added := hoststate.Folder{Path: path, Git: git.Git, InPlace: cmd.InPlace || !git.CanWorktree}
	cfg, err = dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		if _, err := rules.Check(cmd.Args.Path, listedFolders(*c)); err != nil {
			return err
		}
		if added.Label, err = uniqueLabel(c.Folders, label, path); err != nil {
			return err
		}
		c.Folders = append(c.Folders, added)
		return nil
	})
	if err != nil {
		return err
	}

	running, reported := cmd.waitFolderReport(dir, cfg.Revision)
	p := cmd.printer()
	if p.json {
		return p.printJSON(folderChangeView{Folder: newFolderView(added), Reported: reported})
	}
	_, err = fmt.Fprintf(p.out, "Added %s (%s). %s\n", clean(added.Label), clean(displayPath(added.Path)),
		reportLine(running, reported))
	return err
}

func listedFolders(cfg hoststate.Config) []folders.Listed {
	out := make([]folders.Listed, 0, len(cfg.Folders))
	for _, f := range cfg.Folders {
		out = append(out, folders.Listed{Path: f.Path, Label: f.Label})
	}
	return out
}

func uniqueLabel(list []hoststate.Folder, label, path string) (string, error) {
	taken := func(l string) bool {
		for _, f := range list {
			if strings.EqualFold(f.Label, l) {
				return true
			}
		}
		return false
	}

	if label != "" {
		if taken(label) {
			return "", errors.New("the label " + strconv.Quote(label) + " is taken: choose another with --label")
		}
		return label, nil
	}

	base := []rune(filepath.Base(path))
	for n := 1; ; n++ {
		suffix := ""
		if n > 1 {
			suffix = "-" + strconv.Itoa(n)
		}
		l := string(base[:min(len(base), maxLabel-len(suffix))]) + suffix
		if !taken(l) {
			return l, nil
		}
	}
}

// the server refuses the same characters in a folder path, and one such folder would stop every state report
func pathControl(r rune) bool {
	return unicode.Is(unicode.Cc, r) ||
		r == 0x061C || r == 0x200E || r == 0x200F || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069
}

func validText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
