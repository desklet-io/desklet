package atomicfile

import (
	"errors"
	"syscall"
)

const errSharingViolation = syscall.Errno(32)

// a reader holding the file without FILE_SHARE_DELETE blocks a replace for a moment
func busy(err error) bool {
	return errors.Is(err, errSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}
