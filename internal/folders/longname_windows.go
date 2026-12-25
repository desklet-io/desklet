package folders

import "golang.org/x/sys/windows"

func longName(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}

	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return path
	}
	return windows.UTF16ToString(buf[:n])
}
