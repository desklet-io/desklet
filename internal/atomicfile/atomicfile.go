package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	retryFor   = 2 * time.Second
	retryEvery = 10 * time.Millisecond
)

type Pending struct {
	f    *os.File
	path string
}

func Create(path string) (*Pending, error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp file: %w", err)
	}
	return &Pending{f: f, path: path}, nil
}

func (p *Pending) Commit(data []byte) error {
	if _, err := p.f.Write(data); err != nil {
		return fmt.Errorf("write %s: %w", p.path, err)
	}
	if err := p.f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", p.path, err)
	}
	if err := p.f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", p.path, err)
	}
	if err := os.Chmod(p.f.Name(), 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", p.path, err)
	}

	if err := Retry(func() error { return os.Rename(p.f.Name(), p.path) }); err != nil {
		return fmt.Errorf("replace %s: %w", p.path, err)
	}

	if err := syncDir(filepath.Dir(p.path)); err != nil {
		return fmt.Errorf("persist %s: %w", p.path, err)
	}
	return nil
}

func (p *Pending) Abort() {
	_ = p.f.Close()
	_ = os.Remove(p.f.Name())
}

func Write(path string, data []byte) error {
	p, err := Create(path)
	if err != nil {
		return err
	}
	defer p.Abort()
	return p.Commit(data)
}

func Read(path string) ([]byte, error) {
	var data []byte
	err := Retry(func() error {
		var err error
		data, err = os.ReadFile(path)
		return err
	})
	return data, err
}

func Remove(path string) error {
	return Retry(func() error { return os.Remove(path) })
}

// Retry repeats fn while another process holds the file for a moment, which only Windows refuses
func Retry(fn func() error) error {
	deadline := time.Now().Add(retryFor)
	for {
		err := fn()
		if err == nil || !busy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(retryEvery)
	}
}
