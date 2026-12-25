package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const (
	StagedAll       = "the staging area"
	maxStaged       = 200_000
	maxIndexBytes   = int64(512 << 20)
	stagedIndexFile = "staged-index"
	stagedStartFile = "staged-start"
)

var unusableIndex = []byte("unusable\n")

func (b *Base) snapshotStaged(ctx context.Context) error {
	listing, err := b.stagedListing(ctx)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(b.Private, stagedStartFile), listing, 0o600); err != nil {
		return fmt.Errorf("save staged entries: %w", err)
	}
	return nil
}

func (b *Base) checkStaged(ctx context.Context, o *objects, set *Set) error {
	if !b.InPlace {
		return nil
	}

	staged, err := b.stagedChanges(ctx, o, set.Head)
	if err != nil {
		return err
	}
	set.Staged = staged
	if len(staged) > 0 {
		set.State += " staged:" + strings.Join(staged, "\x00")
	}
	return nil
}

func (b *Base) stagedChanges(ctx context.Context, o *objects, head string) ([]string, error) {
	start, err := os.ReadFile(filepath.Join(b.Private, stagedStartFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read staged entries: %w", err)
	}
	end, err := b.stagedListing(ctx)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(start, end) {
		return nil, nil
	}

	before, okStart := parseStaged(start)
	after, okEnd := parseStaged(end)
	if !okStart || !okEnd {
		return []string{StagedAll}, nil
	}

	var paths []string
	for p := range after {
		if before[p] != after[p] {
			paths = append(paths, p)
		}
	}
	for p := range before {
		if _, kept := after[p]; !kept {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)

	var headTree string
	switch {
	case head == b.Head:
		headTree = b.HeadTree
	case head != "":
		if headTree, err = o.commitTree(head); err != nil {
			return nil, err
		}
	}

	var staged []string
	for _, p := range paths {
		differs, err := stagedDiffers(o, headTree, p, after[p])
		if err != nil {
			return nil, err
		}
		if differs {
			staged = append(staged, strings.ToValidUTF8(p, "�"))
		}
	}
	return staged, nil
}

func stagedDiffers(o *objects, headTree, path, entry string) (bool, error) {
	if strings.Contains(entry, "\n") {
		return true, nil
	}

	mode, id, ok, err := o.entry(headTree, path)
	if errors.Is(err, ErrTampered) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !ok || mode == modeTree {
		return entry != "", nil
	}
	return entry != mode+" "+id+" 0", nil
}

func (b *Base) stagedListing(ctx context.Context) ([]byte, error) {
	data, ok, err := readIndex(filepath.Join(b.GitDir, "index"))
	if err != nil || !ok {
		return unusableIndex, err
	}
	if data == nil {
		return []byte{}, nil
	}

	g := b.git()
	g.index = filepath.Join(b.Private, stagedIndexFile)
	if err := os.WriteFile(g.index, data, 0o600); err != nil {
		return nil, fmt.Errorf("copy the staging area: %w", err)
	}
	return g.run(ctx, nil, "ls-files", "-s", "-z")
}

func readIndex(path string) (data []byte, ok bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat the staging area: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxIndexBytes {
		return nil, false, nil
	}

	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, fmt.Errorf("open the staging area: %w", err)
	}
	defer f.Close()

	if st, err := f.Stat(); err != nil || !os.SameFile(fi, st) {
		return nil, false, nil
	}
	data, err = io.ReadAll(io.LimitReader(f, maxIndexBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read the staging area: %w", err)
	}
	if int64(len(data)) > maxIndexBytes {
		return nil, false, nil
	}
	return data, true, nil
}

func parseStaged(listing []byte) (map[string]string, bool) {
	if bytes.Equal(listing, unusableIndex) {
		return nil, false
	}

	entries := map[string]string{}
	n := 0
	for rec := range bytes.SplitSeq(bytes.TrimSuffix(listing, []byte{0}), []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		n++
		if n > maxStaged {
			return nil, false
		}
		meta, path, found := bytes.Cut(rec, []byte{'\t'})
		if !found {
			return nil, false
		}
		if prev, seen := entries[string(path)]; seen {
			meta = append([]byte(prev+"\n"), meta...)
		}
		entries[string(path)] = string(meta)
	}
	return entries, true
}
