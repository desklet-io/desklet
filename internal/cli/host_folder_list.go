package cli

import (
	"fmt"
)

type HostFolderListCommand struct {
	CommonHandler
}

func (cmd *HostFolderListCommand) Execute([]string) error {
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

	views := make([]folderView, 0, len(cfg.Folders))
	for _, f := range cfg.Folders {
		views = append(views, newFolderView(f))
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(struct {
			Folders []folderView `json:"folders"`
		}{views})
	}
	if len(views) == 0 {
		_, err := fmt.Fprintln(p.out, "No folders yet: add one with `desklet host folder add <path>`.")
		return err
	}

	return p.table([]string{"LABEL", "PATH", "GIT", "WORKS", "RULES"}, folderRows(views))
}
