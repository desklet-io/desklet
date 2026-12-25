package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	"github.com/desklet-io/desklet/internal/proc"
)

type Listen struct {
	Addr   string
	Socket string
}

func BridgeArgs(listens []Listen, argv []string) []string {
	args := make([]string, 0, 2*len(listens)+1+len(argv))
	for _, l := range listens {
		args = append(args, "--listen", l.Addr+"="+l.Socket)
	}
	return append(append(args, "--"), argv...)
}

type BridgeOpts struct {
	Listens []Listen
	Control bool
	Argv    []string
}

func ParseBridgeArgs(args []string) (BridgeOpts, error) {
	var o BridgeOpts
	for len(args) > 0 {
		switch args[0] {
		case "--":
			if len(args) == 1 {
				return BridgeOpts{}, errors.New("sandbox-init: no command after --")
			}
			o.Argv = args[1:]
			return o, nil
		case "--control":
			o.Control = true
			args = args[1:]
		case "--listen":
			if len(args) < 2 {
				return BridgeOpts{}, errors.New("sandbox-init: --listen needs addr=socket")
			}
			addr, socket, ok := strings.Cut(args[1], "=")
			if !ok || addr == "" || socket == "" {
				return BridgeOpts{}, fmt.Errorf("sandbox-init: bad --listen %q", args[1])
			}
			o.Listens = append(o.Listens, Listen{Addr: addr, Socket: socket})
			args = args[2:]
		default:
			return BridgeOpts{}, fmt.Errorf("sandbox-init: unexpected argument %q", args[0])
		}
	}
	return BridgeOpts{}, errors.New("sandbox-init: no command")
}

func RunInit(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	o, err := ParseBridgeArgs(args)
	if err != nil {
		return 2, err
	}

	cmd := exec.Command(o.Argv[0], o.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	proc.LimitRun()
	if o.Control {
		return proc.RunLeader(ctx, os.NewFile(3, "control"), os.NewFile(4, "reply"), cmd)
	}
	return RunBridge(ctx, o.Listens, cmd)
}

func RunBridge(ctx context.Context, listens []Listen, cmd *exec.Cmd) (int, error) {
	var lc net.ListenConfig
	lns := make([]net.Listener, 0, len(listens))
	defer func() {
		for _, ln := range lns {
			_ = ln.Close()
		}
	}()

	for _, l := range listens {
		ln, err := lc.Listen(ctx, "tcp", l.Addr)
		if err != nil {
			return 1, fmt.Errorf("sandbox-init: listen on %s: %w", l.Addr, err)
		}
		lns = append(lns, ln)
		go serveBridge(ln, l.Socket)
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("sandbox-init: start %s: %w", cmd.Path, err)
	}

	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-signals:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	close(done)
	if err == nil {
		return 0, nil
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		return 1, fmt.Errorf("sandbox-init: wait for %s: %w", cmd.Path, err)
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), nil
	}
	return cmd.ProcessState.ExitCode(), nil
}

func serveBridge(ln net.Listener, socket string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go forward(conn, socket)
	}
}

type halfCloser interface {
	net.Conn
	CloseWrite() error
}

func forward(conn net.Conn, socket string) {
	defer conn.Close()

	up, err := net.Dial("unix", socket)
	if err != nil {
		return
	}
	defer up.Close()

	var wg sync.WaitGroup
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if hc, ok := dst.(halfCloser); ok {
			_ = hc.CloseWrite()
		}
	}
	wg.Go(func() { pipe(up, conn) })
	pipe(conn, up)
	wg.Wait()
}
