package host

import "golang.org/x/sys/windows"

func osVersion() string {
	v := windows.RtlGetVersion()
	return windowsVersion(v.MajorVersion, v.MinorVersion, v.BuildNumber)
}
