package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/desklet-io/desklet/internal/hoststate"
)

type HostFolderRemoveCommand struct {
	Args HostFolderRefArgs `positional-args:"yes"`

	CommonHandler
}

type HostFolderRefArgs struct {
	Folder string `positional-arg-name:"path|label" required:"yes" description:"the folder's path or label"`
}

func (cmd *HostFolderRemoveCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	var removed hoststate.Folder
	cfg, err := dir.UpdateConfig(cmd.Ctx, func(c *hoststate.Config) error {
		i := findFolder(c.Folders, cmd.Args.Folder)
		if i < 0 {
			return noFolder(cmd.Args.Folder)
		}
		removed = c.Folders[i]
		if err := dir.CheckRemovable(removed); err != nil {
			return err
		}
		c.Folders = slices.Delete(c.Folders, i, i+1)
		return nil
	})
	if err != nil {
		return err
	}

	running, reported := cmd.waitFolderReport(dir, cfg.Revision)
	p := cmd.printer()
	if p.json {
		return p.printJSON(folderChangeView{Folder: newFolderView(removed), Reported: reported})
	}
	_, err = fmt.Fprintf(p.out, "Removed %s (%s). %s\n", clean(removed.Label), clean(displayPath(removed.Path)),
		reportLine(running, reported))
	return err
}

func findFolder(list []hoststate.Folder, ref string) int {
	if i := slices.IndexFunc(list, func(f hoststate.Folder) bool { return strings.EqualFold(f.Label, ref) }); i >= 0 {
		return i
	}
	want := hoststate.ResolvePath(ref)
	return slices.IndexFunc(list, func(f hoststate.Folder) bool { return hoststate.ResolvePath(f.Path) == want })
}
