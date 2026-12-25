//go:build !linux

package sandbox

func tmpfsSize() uint64 { return 0 }
