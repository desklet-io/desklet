package host

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
)

const (
	maxOSVersion   = 64
	maxHostName    = 64
	windows11Build = 22000
)

func platformName() string {
	switch runtime.GOOS {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

func DefaultName() string {
	name, err := os.Hostname()
	if err != nil || name == "" {
		return "Computer"
	}
	name, _, _ = strings.Cut(name, ".")
	return clip(name, maxHostName)
}

func parseSwVers(out []byte) string {
	v := strings.TrimSpace(string(out))
	if v == "" {
		return ""
	}
	return clip("macOS "+v, maxOSVersion)
}

func parseOSRelease(data []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "PRETTY_NAME=")
		if !ok {
			continue
		}
		if u, err := strconv.Unquote(v); err == nil {
			v = u
		} else {
			v = strings.Trim(v, `'"`)
		}
		return clip(v, maxOSVersion)
	}
	return ""
}

func windowsVersion(major, minor, build uint32) string {
	name := fmt.Sprintf("Windows %d", major)
	if major == 10 && build >= windows11Build {
		name = "Windows 11"
	}
	return clip(fmt.Sprintf("%s (%d.%d.%d)", name, major, minor, build), maxOSVersion)
}
