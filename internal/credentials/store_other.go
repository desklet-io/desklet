//go:build !windows

package credentials

func protectDir(string) error {
	return nil
}
