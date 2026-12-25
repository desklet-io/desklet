package cli

import (
	"fmt"

	"github.com/desklet-io/desklet/internal/hoststate"
)

type HostFolderDeliverCommand struct {
	Args HostFolderDeliverArgs `positional-args:"yes"`

	CommonHandler
}

type HostFolderDeliverArgs struct {
	Folder string `positional-arg-name:"path|label" required:"yes" description:"the folder's path or label"`
	Limit  string `positional-arg-name:"none|merge|push|pr" required:"yes" description:"none, merge (commit and merge), push (also push) or pr (also open a pull request; default)"`
}

type folderDeliverView struct {
	Folder   string `json:"folder"`
	Deliver  string `json:"deliver"`
	Reported bool   `json:"reported"`
}

var deliverLines = map[string]string{
	hoststate.DeliverNone:  "Desklet can't merge, push or open pull requests from %s.",
	hoststate.DeliverMerge: "Desklet can merge in %s, but not push or open pull requests.",
	hoststate.DeliverPush:  "Desklet can merge and push from %s, but not open pull requests.",
	hoststate.DeliverPR:    "Desklet can merge, push and open pull requests from %s.",
}

func (cmd *HostFolderDeliverCommand) Execute([]string) error {
	if !hoststate.ValidDeliver(cmd.Args.Limit) {
		return usageError("invalid limit %q: use none, merge, push or pr", cmd.Args.Limit)
	}

	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	var folder hoststate.Folder
	cfg, err := dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		i := findFolder(c.Folders, cmd.Args.Folder)
		if i < 0 {
			return noFolder(cmd.Args.Folder)
		}
		if !c.Folders[i].Git {
			return fmt.Errorf("%s is not a git repository, so Desklet delivers nothing from it", clean(c.Folders[i].Label))
		}
		c.Folders[i].Deliver = cmd.Args.Limit
		folder = c.Folders[i]
		return nil
	})
	if err != nil {
		return err
	}

	running, reported := cmd.waitFolderReport(dir, cfg.Revision)
	p := cmd.printer()
	if p.json {
		return p.printJSON(folderDeliverView{Folder: folder.Label, Deliver: folder.Deliver, Reported: reported})
	}
	_, err = fmt.Fprintf(p.out, deliverLines[folder.Deliver]+" %s\n", clean(folder.Label), reportLine(running, reported))
	return err
}
