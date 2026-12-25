package cli

import "fmt"

type HostUninstallCommand struct {
	CommonHandler
}

func (cmd *HostUninstallCommand) Execute([]string) error {
	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}
	svc, err := cmd.service()
	if err != nil {
		return err
	}
	if err := svc.Uninstall(cmd.Ctx); err != nil {
		return err
	}

	p := cmd.printer()
	if p.json {
		return p.printJSON(hostInstallView{Service: svc.Location(), Log: dir.LogPath()})
	}
	_, err = fmt.Fprintln(p.out, "Uninstalled: Desklet no longer starts with your login. "+
		"The connection and the folders stay; `desklet host run` still works.")
	return err
}
