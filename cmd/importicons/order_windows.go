package main

import (
	"os"
	"syscall"
)

// fileOrder returns when a file was created and its number in the file
// system: together they give the order in which NEI wrote the icons, even
// for files created within one clock tick.
func fileOrder(path string) (born int64, num uint64, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	var d syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &d) != nil {
		return 0, 0, false
	}
	// The top 16 bits of an NTFS file number count its reuses.
	num = uint64(d.FileIndexHigh&0xffff)<<32 | uint64(d.FileIndexLow)
	return d.CreationTime.Nanoseconds(), num, true
}
