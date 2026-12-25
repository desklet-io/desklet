//go:build !darwin

package host

import "errors"

const awakeSupported = false

func startAwake() (func(), error) {
	return nil, errors.ErrUnsupported
}
