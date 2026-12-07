package main

import (
	"os"
	"syscall"
	"unsafe"
)

// enableANSI turns on escape sequences in the Windows console; without it
// colours are switched off.
func enableANSI() {
	k := syscall.NewLazyDLL("kernel32.dll")
	get, set := k.NewProc("GetConsoleMode"), k.NewProc("SetConsoleMode")
	h := syscall.Handle(os.Stderr.Fd())
	var mode uint32
	if r, _, _ := get.Call(uintptr(h), uintptr(unsafe.Pointer(&mode))); r == 0 {
		useColor = false
		return
	}
	const vtProcessing = 0x0004
	if r, _, _ := set.Call(uintptr(h), uintptr(mode|vtProcessing)); r == 0 {
		useColor = false
	}
}
