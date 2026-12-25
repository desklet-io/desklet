package host

import (
	"context"
	"os/exec"
	"time"
)

func osVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sw_vers", "-productVersion").Output()
	if err != nil {
		return "macOS"
	}
	return parseSwVers(out)
}
