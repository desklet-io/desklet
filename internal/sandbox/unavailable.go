package sandbox

import (
	"fmt"
	"strings"
)

type UnavailableError struct {
	Reason   string
	Fix      string
	Commands []string
	// where to run the commands, when that is not this terminal
	In string
}

func (e *UnavailableError) Error() string {
	if e.Fix == "" {
		return e.Reason
	}
	return e.Reason + "; " + e.Fix
}

const (
	FixInstallBwrap = "install bubblewrap: sudo apt install bubblewrap"
	FixAppArmor     = "allow bubblewrap to use user namespaces: put an AppArmor profile for /usr/bin/bwrap with " +
		"`userns,` into /etc/apparmor.d/bwrap-userns and load it with sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns"
	FixWSL2 = "use WSL 2: wsl --set-version <distribution> 2"

	inPowerShell = "PowerShell on Windows"
)

func AppArmorCommands() []string {
	return []string{
		`printf 'abi <abi/4.0>,\ninclude <tunables/global>\nprofile bwrap /usr/bin/bwrap flags=(unconfined) {\n  userns,\n  ` +
			`include if exists <local/bwrap>\n}\n' | sudo tee /etc/apparmor.d/bwrap-userns`,
		"sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns",
	}
}

func bwrapMissing(has func(program string) bool) *UnavailableError {
	e := &UnavailableError{Reason: "bubblewrap is not installed", Fix: FixInstallBwrap,
		Commands: []string{"sudo apt install bubblewrap"}}
	if has("apt") {
		return e
	}

	for _, m := range [][2]string{
		{"dnf", "sudo dnf install bubblewrap"},
		{"pacman", "sudo pacman -S bubblewrap"},
		{"zypper", "sudo zypper install bubblewrap"},
	} {
		if has(m[0]) {
			e.Fix, e.Commands = "install bubblewrap: "+m[1], []string{m[1]}
			return e
		}
	}
	return e
}

func wsl1(osRelease, distribution string) *UnavailableError {
	if !strings.Contains(osRelease, "Microsoft") {
		return nil
	}
	if distribution == "" {
		distribution = "Ubuntu"
	}
	return &UnavailableError{Reason: "WSL 1 cannot run bubblewrap", Fix: FixWSL2, In: inPowerShell,
		Commands: []string{fmt.Sprintf("wsl --set-version %q 2", distribution)}}
}

func bwrapUnavailable(stderr, restrictUserns string) *UnavailableError {
	stderr = strings.TrimSpace(stderr)
	switch {
	case strings.TrimSpace(restrictUserns) == "1" && userNamespaceDenied(stderr):
		return &UnavailableError{Reason: "AppArmor does not let bubblewrap create user namespaces", Fix: FixAppArmor,
			Commands: AppArmorCommands()}
	case userNamespaceDenied(stderr):
		return &UnavailableError{Reason: "this system does not allow user namespaces: " + stderr}
	default:
		return &UnavailableError{Reason: "bubblewrap does not run: " + stderr}
	}
}

func userNamespaceDenied(stderr string) bool {
	for _, s := range []string{"RTM_NEWADDR", "setting up uid map", "No permissions to create", "Operation not permitted"} {
		if strings.Contains(stderr, s) {
			return true
		}
	}
	return false
}
