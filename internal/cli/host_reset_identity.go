package cli

import (
	"errors"
	"fmt"

	"github.com/desklet-io/desklet/internal/hoststate"
)

const resetIdentityHelp = "Remove a connection copied from another computer. Keeps the folders and keys. Then run " +
	"`desklet host connect`."

type HostResetIdentityCommand struct {
	CommonHandler
}

type resetIdentityView struct {
	Reset       bool `json:"reset"`
	HostRunning bool `json:"hostRunning"`
}

func (cmd *HostResetIdentityCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}

	running, err := cmd.reset(dir)
	if err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(resetIdentityView{Reset: true, HostRunning: running})
	}
	_, err = fmt.Fprintln(p.out, "Reset: this computer no longer logs in as the other one. Its folders and model keys "+
		"stay. Run `desklet host connect` to connect it as a computer of its own.")
	return err
}

func (cmd *HostResetIdentityCommand) reset(dir *hoststate.Dir) (running bool, err error) {
	unlock, err := dir.Lock()
	switch {
	case errors.Is(err, hoststate.ErrLocked):
		return true, cmd.resetRunning(dir)
	case err != nil:
		return false, err
	}
	defer unlock()

	if err := dir.Store().Delete(); err != nil {
		return false, err
	}
	return false, dir.RemoveSync()
}

func (cmd *HostResetIdentityCommand) resetRunning(dir *hoststate.Dir) error {
	if err := dir.Store().Delete(); err != nil {
		return err
	}
	if !cmd.waitStatus(dir, connectReportWait, func(st hoststate.Status) bool {
		return st.State == hoststate.StateNotConnected || st.State == hoststate.StateConnectAgain
	}) {
		return &hintError{
			err: errors.New("the running host did not let go of the connection"),
			hint: "stop the host (`desklet host uninstall`, or Ctrl+C where `desklet host run` runs), " +
				"then run `desklet host reset-identity` again",
		}
	}
	return dir.RemoveSync()
}
