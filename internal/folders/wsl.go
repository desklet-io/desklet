package folders

import "regexp"

var windowsDrive = regexp.MustCompile(`^/mnt/[a-z](/|$)`)

// OnWindowsDrive: WSL puts the Windows PATH into its own; those programs can't run in the sandbox, and reading them is slow
func OnWindowsDrive(path string) bool {
	return windowsDrive.MatchString(path)
}
