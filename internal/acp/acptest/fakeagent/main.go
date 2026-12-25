package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/desklet-io/desklet/internal/acp/acptest"
)

// a test that dies before its cleanup must not leave a fake agent behind for good
const leftoverLife = 5 * time.Minute

// lingerDefault is set with -ldflags for a host whose fake runtime passes no flags
var lingerDefault string

func main() {
	var opts acptest.Opts
	flag.IntVar(&opts.Protocol, "protocol", 1, "protocol version answered in initialize")
	flag.BoolVar(&opts.NoLoad, "no-load", false, "no session/load")
	flag.BoolVar(&opts.NoResume, "no-resume", false, "no session/resume")
	flag.BoolVar(&opts.NoHTTP, "no-http", false, "no HTTP MCP servers")
	flag.BoolVar(&opts.AuthRequired, "auth-required", false, "answer session/new with -32000")
	flag.BoolVar(&opts.Bypass, "bypass", false, "offer the bypassPermissions mode")
	flag.DurationVar(&opts.ModeDelay, "mode-delay", 0, "sleep this long before answering a mode change")
	flag.BoolVar(&opts.HomeSessions, "home-sessions", false, "keep sessions in $FAKE_ACP_HOME; refuse to reopen others")
	flag.StringVar(&opts.SessionID, "session-id", "", "answer session/new with this session id")
	linger := flag.Bool("linger", lingerDefault == "1", "ignore stdin EOF, SIGTERM and SIGPIPE for up to 5 minutes")
	version := flag.Bool("version", false, "print the version")
	sleep := flag.Bool("sleep", false, "sleep for up to 5 minutes (the spawned child)")
	flag.Parse()

	switch {
	case *version:
		fmt.Println("fake-acp 1.0.0")
		return
	case *sleep:
		time.Sleep(leftoverLife)
		return
	}

	cwd, err := os.Getwd()
	if err == nil {
		err = acptest.WritePID(cwd, os.Getpid())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if *linger {
		signal.Ignore(syscall.SIGTERM, syscall.SIGPIPE)
	}

	opts.Spawn = spawn
	if err := acptest.Serve(os.Stdin, os.Stdout, opts); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}

	if *linger {
		time.Sleep(leftoverLife)
	}
}

func spawn(cwd string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}

	cmd := exec.Command(self, "--sleep")
	cmd.Dir = cwd
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	go cmd.Wait() //nolint:errcheck // reaps the child once it is killed
	return cmd.Process.Pid, nil
}
