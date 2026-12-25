//go:build !darwin && !windows

package host

import "os"

func osVersion() string {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if data, err := os.ReadFile(p); err == nil {
			if v := parseOSRelease(data); v != "" {
				return v
			}
		}
	}
	return "Linux"
}
