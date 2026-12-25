//go:build !darwin && !windows

package cli

func markDownloaded(string) error { return nil }
