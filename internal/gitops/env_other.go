//go:build !darwin && !linux

package gitops

import "context"

func serviceSSHAuthSock(context.Context) (string, bool) { return "", false }
