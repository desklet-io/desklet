package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/desklet-io/desklet/internal/hoststate"
	"github.com/desklet-io/desklet/internal/runtimes"
	"github.com/desklet-io/desklet/internal/service"
)

type HostInstallCommand struct {
	MaxRuns   int  `long:"max-runs" default:"2" description:"how many agents may work at once, 1 to 20"`
	KeepAwake bool `long:"keep-awake" description:"keep the Mac from sleeping while agents work (macOS only)"`

	CommonHandler

	exe func() (string, error)
}

type hostInstallView struct {
	Installed bool   `json:"installed"`
	Service   string `json:"service"`
	Log       string `json:"log"`
}

func (cmd *HostInstallCommand) Execute([]string) error {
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
	if _, err := dir.Store().Load(); err != nil {
		return hostErr(err)
	}

	svc, err := cmd.service()
	if err != nil {
		return err
	}
	saved, dropped, err := cmd.safeService(dir)
	if err != nil {
		return err
	}
	if err := cmd.install(dir, svc, saved, dropped); err != nil {
		return err
	}

	v := hostInstallView{Installed: true, Service: svc.Location(), Log: dir.LogPath()}
	p := cmd.printer()
	if p.json {
		return p.printJSON(v)
	}
	if _, err := fmt.Fprintf(p.out, "Installed: Desklet runs your agents on this computer whenever you are logged in.\n"+
		"Service: %s\nLog:     %s\n", v.Service, v.Log); err != nil {
		return err
	}
	if hint := svc.Hint(); hint != "" {
		p.info("%s", hint)
	}
	return nil
}

func (cmd *HostInstallCommand) install(dir *hoststate.Dir, svc *service.Service, saved hoststate.Service,
	dropped []string) error {
	for _, d := range dropped {
		if d != "" {
			cmd.printer().info("warning: left %s out of the service PATH: agents can change it", d)
		}
	}

	args, err := cmd.serviceArgs(dir)
	if err != nil {
		return err
	}
	if err := dir.SaveService(saved); err != nil {
		return err
	}
	return svc.Install(cmd.Ctx, service.Spec{Exe: saved.Exe, Args: args, LogDir: filepath.Dir(dir.LogPath())})
}

func (cmd *HostInstallCommand) safeService(dir *hoststate.Dir) (saved hoststate.Service, dropped []string, err error) {
	writable, err := runtimes.AgentWritable(dir)
	if err != nil {
		return hoststate.Service{}, nil, err
	}

	executable := service.Executable
	if cmd.exe != nil {
		executable = cmd.exe
	}
	exe, err := executable()
	if err != nil {
		return hoststate.Service{}, nil, err
	}
	target, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return hoststate.Service{}, nil, fmt.Errorf("resolve %s: %w", exe, err)
	}
	for _, d := range []string{filepath.Dir(exe), filepath.Dir(target)} {
		if _, dropped := runtimes.SafePath(d, writable); len(dropped) > 0 {
			return hoststate.Service{}, nil, fmt.Errorf("desklet runs from %s, which agents can change: "+
				"install it outside the folders you add", exe)
		}
	}

	path, dropped := runtimes.SafePath(os.Getenv("PATH"), writable)
	return hoststate.Service{Path: path, Exe: exe}, dropped, nil
}

func (cmd *HostInstallCommand) serviceArgs(dir *hoststate.Dir) ([]string, error) {
	args := []string{"host", "run", "--service"}
	def, err := hoststate.DefaultDir()
	if err != nil {
		return nil, err
	}
	if dir.Root() != def {
		root, err := filepath.Abs(dir.Root())
		if err != nil {
			return nil, err
		}
		args = append(args, "--host-dir", root)
	}

	args = append(args, "--max-runs", strconv.Itoa(cmd.MaxRuns))
	if cmd.KeepAwake {
		args = append(args, "--keep-awake")
	}
	return args, nil
}
