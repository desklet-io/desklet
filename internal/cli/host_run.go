package cli

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/desklet-io/desklet/internal/host"
	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/service"
)

const (
	minRuns = 1
	maxRuns = 20
)

type HostRunCommand struct {
	MaxRuns   int  `long:"max-runs" default:"2" description:"how many agents may work at once, 1 to 20"`
	KeepAwake bool `long:"keep-awake" description:"keep the Mac from sleeping while agents work (macOS only)"`
	Service   bool `long:"service" hidden:"yes" description:"run as the login service"`

	CommonHandler
}

func (cmd *HostRunCommand) Execute([]string) error {
	if err := checkMaxRuns(cmd.MaxRuns); err != nil {
		return err
	}
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	var exe string
	if cmd.Service {
		if err := applyServicePath(dir); err != nil {
			return err
		}
		if exe, err = service.Executable(); err != nil {
			return err
		}
		freeConsole()
	}

	logFile := dir.HostLog()
	defer func() { _ = logFile.Close() }()
	var out io.Writer = logFile
	if !cmd.Service {
		out = io.MultiWriter(cmd.Stderr, logFile)
	}

	log := slog.New(slog.NewTextHandler(out, nil))
	if own, err := cmd.addOwnFolder(dir); err != nil {
		log.Warn("no folder for agents that work only with your desks", "err", err)
	} else if own != nil {
		log.Info("added an empty folder for agents that work only with your desks", "path", own.Path)
	}

	opts := host.Opts{
		Dir: dir, Log: log, Version: cmd.Version, MaxRuns: cmd.MaxRuns,
		KeepAwake: cmd.KeepAwake, Specs: cmd.seams.specs, HTTP: cmd.HTTPClient(), ServiceExe: exe,
		SetPath: func(p string) { _ = os.Setenv("PATH", p) }, Forge: cmd.seams.forge,
	}
	if cmd.seams.protection != nil {
		opts.Protection = cmd.seams.protection(dir)
	}

	h := host.New(opts)
	err = h.Run(cmd.Ctx)
	if errors.Is(err, hoststate.ErrLocked) {
		if st, serr := dir.LoadStatus(); serr == nil && st.PID > 0 {
			return fmt.Errorf("the host is already running (pid %d)", st.PID)
		}
		return errors.New("the host is already running")
	}
	return err
}

func applyServicePath(dir *hoststate.Dir) error {
	svc, err := dir.LoadService()
	if err != nil || svc.Path == "" {
		return err
	}
	return os.Setenv("PATH", svc.Path)
}

func checkMaxRuns(n int) error {
	if n < minRuns || n > maxRuns {
		return usageError("invalid --max-runs \"%d\": use %d to %d", n, minRuns, maxRuns)
	}
	return nil
}
