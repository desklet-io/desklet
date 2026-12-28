//go:build linux || darwin

package proc

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	leaderReply  = 2 * time.Second
	maxReplyLine = 4 << 20
)

var errLeaderDone = errors.New("the supervisor has ended")

type leader struct {
	control *os.File
	replies chan string
	done    chan struct{}

	mu        sync.Mutex
	confirmed atomic.Bool
	broken    atomic.Bool
}

func newLeader(control, reply *os.File) *leader {
	l := &leader{control: control, replies: make(chan string, 8), done: make(chan struct{})}
	go l.read(reply)
	return l
}

func (l *leader) read(reply *os.File) {
	defer close(l.done)
	defer reply.Close()

	sc := bufio.NewScanner(reply)
	sc.Buffer(make([]byte, 0, 64<<10), maxReplyLine)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "left 0":
			l.confirmed.Store(true)
		case strings.HasPrefix(line, "left "), strings.HasPrefix(line, "error "):
			l.broken.Store(true)
		case strings.HasPrefix(line, "exit "):
			continue
		}

		select {
		case l.replies <- line:
		default:
		}
	}

	if !l.confirmed.Load() {
		l.broken.Store(true)
	}
}

// once the run's sandbox is confirmed empty, a gone supervisor leaves nothing to pause or stop
func (l *leader) request(cmd, want string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for drained := false; !drained; {
		select {
		case <-l.replies:
		default:
			drained = true
		}
	}

	if _, err := l.control.WriteString(cmd + "\n"); err != nil {
		// a supervisor that has just ended may have confirmed the empty run in a line not read yet
		l.wait(leaderReply)
		return "", l.gone(fmt.Errorf("send %s: %w", cmd, err))
	}

	timeout := time.After(leaderReply)
	for {
		select {
		case line := <-l.replies:
			if strings.HasPrefix(line, "error ") {
				return "", fmt.Errorf("%s: %s", cmd, strings.TrimPrefix(line, "error "))
			}
			if line == want || strings.HasPrefix(line, want+" ") {
				return line, nil
			}
		case <-l.done:
			return "", l.gone(fmt.Errorf("%s: no answer", cmd))
		case <-timeout:
			return "", fmt.Errorf("%s: no answer in %s", cmd, leaderReply)
		}
	}
}

func (l *leader) gone(err error) error {
	if l.confirmed.Load() {
		return errLeaderDone
	}
	return err
}

func (l *leader) wait(limit time.Duration) {
	select {
	case <-l.done:
	case <-time.After(limit):
	}
}

func (l *leader) freeze() ([]info, error) {
	line, err := l.request("stop", "members")
	if err != nil {
		return nil, err
	}

	var all []info
	for f := range strings.FieldsSeq(strings.TrimPrefix(line, "members")) {
		pid, start, ok := strings.Cut(f, ":")
		p, perr := strconv.Atoi(pid)
		s, serr := strconv.ParseUint(start, 10, 64)
		if !ok || perr != nil || serr != nil {
			return all, fmt.Errorf("stop: bad member %q", f)
		}
		all = append(all, info{pid: p, start: s})
	}

	deadline := time.Now().Add(time.Second)
	for slices.ContainsFunc(all, unstopped) {
		if !time.Now().Before(deadline) {
			return all, errors.New("stop: a process did not stop")
		}
		time.Sleep(pollEvery)
	}
	return all, nil
}

func ignoreDone(err error) error {
	if errors.Is(err, errLeaderDone) {
		return nil
	}
	return err
}
