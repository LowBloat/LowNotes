package main

import "golang.org/x/sys/windows"

// allowForeground lets the LowNotes that is already open come to the front: only
// this process, which the user has just started, may allow it.
func allowForeground() {
	const anyProcess = 0xFFFFFFFF
	_, _, _ = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(anyProcess)
}
