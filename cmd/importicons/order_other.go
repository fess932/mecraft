//go:build !windows

package main

// fileOrder needs creation times, which Go only gives on Windows.
func fileOrder(string) (born int64, num uint64, ok bool) { return 0, 0, false }
