//go:build !darwin && !linux

package sandbox

import "errors"

func tiocsti(int) error {
	return errors.ErrUnsupported
}
