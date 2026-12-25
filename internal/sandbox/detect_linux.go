package sandbox

import (
	"context"
	"os"
	"os/exec"
)

func Available(ctx context.Context) error {
	release, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	if err := wsl1(string(release), os.Getenv("WSL_DISTRO_NAME")); err != nil {
		return err
	}

	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return bwrapMissing(func(program string) bool {
			_, err := exec.LookPath(program)
			return err == nil
		})
	}

	out, err := exec.CommandContext(ctx, bwrap, "--unshare-user", "--unshare-net", "--ro-bind", "/", "/", "--", "true").
		CombinedOutput()
	if err == nil {
		return nil
	}
	restrict, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	return bwrapUnavailable(string(out), string(restrict))
}
