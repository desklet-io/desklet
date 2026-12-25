package hoststate

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
)

const (
	hostLogMax  = 10 << 20
	hostLogKeep = 3
)

type LogWriter struct {
	path string
	max  int64
	keep int

	mu   sync.Mutex
	file *os.File
	size int64
}

func NewLogWriter(path string, maxSize int64, keep int) *LogWriter {
	return &LogWriter{path: path, max: maxSize, keep: keep}
}

func (d *Dir) HostLog() *LogWriter {
	return NewLogWriter(d.LogPath(), hostLogMax, hostLogKeep)
}

// the offer runner reuses its log on every read, so a full log turns into the one kept older log
func OpenRunLog(path string, limit int64) (*os.File, int64, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() >= limit {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, 0, fmt.Errorf("rotate the run log: %w", err)
		}
	}

	f, err := openAppend(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open the run log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("open the run log: %w", err)
	}
	return f, limit - info.Size(), nil
}

func openAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND|noFollow, 0o600)
}

func (w *LogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		if err := w.rotate(); err != nil {
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *LogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

func (w *LogWriter) open() error {
	f, err := openAppend(w.path)
	if err != nil {
		return fmt.Errorf("open the log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return fmt.Errorf("open the log: %w", err)
	}
	w.file, w.size = f, info.Size()
	return nil
}

func (w *LogWriter) rotate() error {
	if err := w.file.Close(); err != nil {
		return fmt.Errorf("rotate the log: %w", err)
	}
	w.file = nil

	for i := w.keep - 1; i > 0; i-- {
		from := w.path
		if i > 1 {
			from += "." + strconv.Itoa(i-1)
		}
		err := os.Rename(from, w.path+"."+strconv.Itoa(i))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("rotate the log: %w", err)
		}
	}
	return w.open()
}
