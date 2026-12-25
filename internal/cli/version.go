package cli

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

type VersionCommand struct {
	CommonHandler
	buildInfo func() (*debug.BuildInfo, bool)
}

type versionView struct {
	Version    string `json:"version"`
	Commit     string `json:"commit,omitempty"`
	CommitTime string `json:"commitTime,omitempty"`
	Modified   bool   `json:"modified,omitempty"`
	Go         string `json:"go,omitempty"`
	OS         string `json:"os"`
	Arch       string `json:"arch"`
}

func (cmd *VersionCommand) Execute([]string) error {
	read := cmd.buildInfo
	if read == nil {
		read = debug.ReadBuildInfo
	}

	v := versionView{Version: cmd.Version, OS: runtime.GOOS, Arch: runtime.GOARCH}
	if info, ok := read(); ok && info != nil {
		v.Go = info.GoVersion
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				v.Commit = s.Value
			case "vcs.time":
				v.CommitTime = s.Value
			case "vcs.modified":
				v.Modified = s.Value == "true"
			}
		}
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(v)
	}
	_, err := fmt.Fprintf(p.out, "desklet %s\n%s\n", v.Version, v.details())
	return err
}

func (v versionView) details() string {
	var parts []string
	if v.Commit != "" {
		commit := "commit " + v.Commit[:min(len(v.Commit), 12)]
		var notes []string
		if date, _, _ := strings.Cut(v.CommitTime, "T"); date != "" {
			notes = append(notes, date)
		}
		if v.Modified {
			notes = append(notes, "modified")
		}
		if len(notes) > 0 {
			commit += " (" + strings.Join(notes, ", ") + ")"
		}
		parts = append(parts, commit)
	}
	if v.Go != "" {
		parts = append(parts, v.Go)
	}
	return strings.Join(append(parts, v.OS+"/"+v.Arch), ", ")
}
