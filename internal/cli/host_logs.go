package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

const defaultLogPoll = 250 * time.Millisecond

type HostLogsCommand struct {
	Follow bool   `short:"f" long:"follow" description:"keep printing new lines"`
	Lines  int    `short:"n" long:"lines" default:"100" description:"how many of the last lines to print"`
	Run    string `long:"run" description:"print a run's log (run_…) instead of the host's"`

	CommonHandler
}

func (cmd *HostLogsCommand) Execute([]string) error {
	if cmd.Lines < 0 {
		return usageError("invalid --lines \"%d\": use 0 or more", cmd.Lines)
	}

	dir, err := cmd.hostDir()
	if err != nil {
		return err
	}
	if err := cmd.checkHostServer(dir); err != nil {
		return err
	}

	path := dir.LogPath()
	if cmd.Run != "" {
		if path, err = dir.RunLogPath(cmd.Run); err != nil {
			return usageError("invalid run id %q", cmd.Run)
		}
	}

	data, info, err := readLog(path)
	switch {
	case errors.Is(err, os.ErrNotExist) && cmd.Run != "":
		return fmt.Errorf("no log for %s on this computer", cmd.Run)
	case errors.Is(err, os.ErrNotExist):
		cmd.printer().info("no host log yet")
	case err != nil:
		return fmt.Errorf("read the log: %w", err)
	}
	out := &cleanWriter{w: cmd.Stdout}
	if _, err := out.Write(lastLines(data, cmd.Lines)); err != nil {
		return err
	}

	if !cmd.Follow {
		return out.Flush()
	}
	f := follower{path: path, info: info, offset: int64(len(data))}
	if err := f.follow(cmd.Common, out); err != nil {
		return err
	}
	return out.Flush()
}

func readLog(path string) (data []byte, info os.FileInfo, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()

	if info, err = file.Stat(); err != nil {
		return nil, nil, err
	}
	data, err = io.ReadAll(file)
	return data, info, err
}

func lastLines(data []byte, n int) []byte {
	if n == 0 {
		return nil
	}

	end := len(data)
	if end > 0 && data[end-1] == '\n' {
		end--
	}
	for i := end - 1; i >= 0; i-- {
		if data[i] != '\n' {
			continue
		}
		n--
		if n == 0 {
			return data[i+1:]
		}
	}
	return data
}

type follower struct {
	path   string
	info   os.FileInfo
	offset int64
}

func (f *follower) follow(c Common, out io.Writer) error {
	poll := c.seams.logPoll
	if poll <= 0 {
		poll = defaultLogPoll
	}

	for {
		if err := f.poll(out); err != nil {
			return err
		}
		select {
		case <-c.Ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

func (f *follower) poll(out io.Writer) error {
	info, err := statID(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the log: %w", err)
	}

	if f.info != nil && (!os.SameFile(f.info, info) || info.Size() < f.offset) {
		if old, err := statID(f.path + ".1"); err == nil && os.SameFile(f.info, old) {
			if _, err := copyFrom(out, f.path+".1", f.offset); err != nil {
				return err
			}
		}
		f.offset = 0
	}
	f.info = info

	if info.Size() <= f.offset {
		return nil
	}
	n, err := copyFrom(out, f.path, f.offset)
	f.offset += n
	return err
}

func statID(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err == nil {
		// on Windows the file id loads lazily by path, so after a rotation it would name the new file
		os.SameFile(info, info)
	}
	return info, err
}

func copyFrom(out io.Writer, path string, offset int64) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("read the log: %w", err)
	}
	defer file.Close()

	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return 0, fmt.Errorf("read the log: %w", err)
	}
	return io.Copy(out, file)
}
