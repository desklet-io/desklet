package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/review"
)

const (
	rulesLocal   = "local"
	rulesBuiltin = "builtin"
)

type HostFolderRulesCommand struct {
	Clear bool                `long:"clear" description:"remove the folder's rules"`
	Args  HostFolderRulesArgs `positional-args:"yes"`

	CommonHandler
}

type HostFolderRulesArgs struct {
	Folder string `positional-arg-name:"path|label" required:"yes" description:"the folder's path or label"`
	File   string `positional-arg-name:"file" description:"a rules file in the review.toml format"`
}

type folderRulesView struct {
	Folder string `json:"folder"`
	Rules  string `json:"rules"`
	Source string `json:"source"`
}

func (cmd *HostFolderRulesCommand) Execute([]string) error {
	if cmd.Clear && cmd.Args.File != "" {
		return usageError("give a file or --clear, not both")
	}

	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	var text string
	if cmd.Args.File != "" {
		data, err := os.ReadFile(cmd.Args.File)
		if err != nil {
			return fmt.Errorf("read rules: %w", err)
		}
		if _, err := review.Parse(data); err != nil {
			return fmt.Errorf("%s: %w", cmd.Args.File, err)
		}
		text = string(data)
	}

	folder, err := cmd.updateRules(dir, text)
	if err != nil {
		return err
	}

	view := folderRulesView{Folder: folder.Label, Rules: folder.Rules, Source: rulesBuiltin}
	if folder.Rules != "" {
		view.Source = rulesLocal
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(view)
	}
	return cmd.printRules(p, view)
}

func (cmd *HostFolderRulesCommand) updateRules(dir *hoststate.Dir, text string) (hoststate.Folder, error) {
	if cmd.Args.File == "" && !cmd.Clear {
		cfg, err := dir.LoadConfig()
		if err != nil {
			return hoststate.Folder{}, err
		}
		i, err := cmd.rulesFolder(cfg.Folders)
		if err != nil {
			return hoststate.Folder{}, err
		}
		return cfg.Folders[i], nil
	}

	var folder hoststate.Folder
	_, err := dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		i, err := cmd.rulesFolder(c.Folders)
		if err != nil {
			return err
		}
		c.Folders[i].Rules = text
		folder = c.Folders[i]
		return nil
	})
	return folder, err
}

func (cmd *HostFolderRulesCommand) rulesFolder(list []hoststate.Folder) (int, error) {
	i := findFolder(list, cmd.Args.Folder)
	if i < 0 {
		return 0, noFolder(cmd.Args.Folder)
	}
	if list[i].Git {
		return 0, fmt.Errorf("%s is a git repository: commit .desklet/review.toml there instead", clean(list[i].Label))
	}
	return i, nil
}

func (cmd *HostFolderRulesCommand) printRules(p printer, v folderRulesView) error {
	switch {
	case v.Source == rulesBuiltin && cmd.Clear:
		_, err := fmt.Fprintf(p.out, "Removed the rules of %s: built-in patterns only.\n", clean(v.Folder))
		return err
	case v.Source == rulesBuiltin:
		_, err := fmt.Fprintln(p.out, "Built-in patterns only.")
		return err
	case cmd.Args.File != "":
		_, err := fmt.Fprintf(p.out, "Saved the rules of %s; the next run uses them.\n", clean(v.Folder))
		return err
	}
	_, err := fmt.Fprintln(p.out, strings.TrimRight(clean(v.Rules), "\n"))
	return err
}
