//go:build !linux

package folders

import "errors"

func exchange(string, string) error {
	return errors.ErrUnsupported
}
