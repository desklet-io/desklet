//go:build !windows

package atomicfile

func busy(error) bool {
	return false
}
