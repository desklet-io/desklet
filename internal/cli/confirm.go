package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"

	"github.com/jessevdk/go-flags"

	"github.com/desklet-io/desklet/internal/agentapi"
)

type confirmation struct {
	yes      bool
	text     string
	retryCmd string
	refused  string
	action   string
}

func (c Common) confirm(a confirmation) error {
	if !a.yes && !c.terminal(c.Stdin) {
		return &flags.Error{Type: flags.ErrRequired,
			Message: "no terminal to ask on: run `" + a.retryCmd + "`"}
	}

	c.printer().info("%s", a.text)
	if a.yes {
		return nil
	}

	_, _ = fmt.Fprint(c.Stderr, "> ")
	line, err := c.readAnswer()
	if c.Ctx.Err() != nil {
		return context.Cause(c.Ctx)
	}
	if err != nil {
		return errors.New(a.refused + ": no answer")
	}
	if !strings.EqualFold(line, "yes") {
		return errors.New(a.refused + ": type yes to " + a.action)
	}
	return nil
}

type serverChange struct {
	srv, current string
	trusted      []string
	doing, ask   string
	command      string
	cancelled    string
}

func (c Common) confirmServerChange(ch serverChange) error {
	u, err := url.Parse(ch.srv)
	if err != nil {
		return fmt.Errorf("parse server: %w", err)
	}
	host := u.Hostname()
	if ch.srv == ch.current || ch.srv == DefaultServer || slices.Contains(ch.trusted, ch.srv) || agentapi.Loopback(host) {
		return nil
	}

	if !c.terminal(c.Stdin, c.Stderr) {
		retry := ch.command + " --server=" + exampleWord(ch.srv)
		if ch.current == "" {
			return fmt.Errorf("%s %s needs a confirmation: run `%s` in a terminal", ch.doing, ch.srv, retry)
		}
		return fmt.Errorf("%s %s replaces %s: run `%s` in a terminal", ch.doing, ch.srv, ch.current, retry)
	}

	p := c.printer()
	if ch.current == "" {
		p.info("%s %s? Type %s to confirm:", ch.ask, ch.srv, host)
	} else {
		p.info("%s %s instead of %s? Type %s to confirm:", ch.ask, ch.srv, ch.current, host)
	}
	line, err := c.readAnswer()
	if c.Ctx.Err() != nil {
		return context.Cause(c.Ctx)
	}
	if err != nil || !strings.EqualFold(line, host) {
		return errors.New(ch.cancelled)
	}
	return nil
}

// reads byte by byte: a buffered reader would take what the next question or the program's own login needs
func (c Common) readAnswer() (string, error) {
	type answer struct {
		line string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		var line []byte
		b := make([]byte, 1)
		for {
			n, err := c.Stdin.Read(b)
			if n > 0 && b[0] != '\n' {
				line = append(line, b[0])
			}
			if n > 0 && b[0] == '\n' {
				got <- answer{line: strings.TrimSpace(string(line))}
				return
			}
			if errors.Is(err, io.EOF) && len(line) > 0 {
				got <- answer{line: strings.TrimSpace(string(line))}
				return
			}
			if err != nil {
				got <- answer{err: err}
				return
			}
		}
	}()

	select {
	case a := <-got:
		if errors.Is(a.err, io.EOF) {
			a.err = errors.New("no answer")
		}
		return a.line, a.err
	case <-c.Ctx.Done():
		return "", context.Cause(c.Ctx)
	}
}

func usageError(format string, args ...any) error {
	return &flags.Error{Type: flags.ErrInvalidChoice, Message: fmt.Sprintf(format, args...)}
}
