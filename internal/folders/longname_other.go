//go:build !windows

package folders

func longName(path string) string {
	return path
}
