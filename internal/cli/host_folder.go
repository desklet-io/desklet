package cli

import (
	"fmt"

	"github.com/desklet-io/desklet/internal/hoststate"
)

type HostFolderCommand struct {
	Add     HostFolderAddCommand     `command:"add" description:"let agents work in a folder"`
	Remove  HostFolderRemoveCommand  `command:"remove" description:"stop agents from working in a folder"`
	List    HostFolderListCommand    `command:"list" description:"list the folders agents may work in"`
	Rules   HostFolderRulesCommand   `command:"rules" description:"show or set the review rules of a folder outside git"`
	Deliver HostFolderDeliverCommand `command:"deliver" description:"set how far Desklet may deliver a folder's changes"`
}

type folderView struct {
	Path    string `json:"path"`
	Label   string `json:"label"`
	Git     bool   `json:"git"`
	InPlace bool   `json:"inPlace"`
	Rules   string `json:"rules,omitempty"`
}

type folderChangeView struct {
	Folder   folderView `json:"folder"`
	Reported bool       `json:"reported"`
}

func newFolderView(f hoststate.Folder) folderView {
	v := folderView{Path: displayPath(f.Path), Label: f.Label, Git: f.Git, InPlace: !f.Copies()}
	if f.Rules != "" {
		v.Rules = rulesLocal
	}
	return v
}

func (c Common) waitFolderReport(dir *hoststate.Dir, revision int) (running, reported bool) {
	if !hostRunning(dir) {
		return false, false
	}
	return true, c.waitStatus(dir, folderReportWait, func(st hoststate.Status) bool {
		return st.ReportedRevision >= revision
	})
}

func noFolder(ref string) error {
	return &hintError{err: fmt.Errorf("no folder %q", ref), hint: "see `desklet host folder list`"}
}

func reportLine(running, reported bool) string {
	switch {
	case reported:
		return "Reported to Desklet."
	case running:
		return "The host has not reported it to Desklet yet; check `desklet host status`."
	}
	return "Desklet sees it once `desklet host run` (or the installed service) runs."
}
