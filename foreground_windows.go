package main

import (
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var user32 = windows.NewLazySystemDLL("user32.dll")

// allowForeground lets the LowNotes that is already open come to the front: only
// this process, which the user has just started, may allow it.
func allowForeground() {
	const anyProcess = 0xFFFFFFFF
	_, _, _ = user32.NewProc("AllowSetForegroundWindow").Call(anyProcess)
}

// openV05 brings a running v0.5 to the front with what this process was asked to
// open, as a second launch of v0.5 does, and says whether there is one.
func openV05(identifier string) bool {
	class, _ := windows.UTF16PtrFromString(identifier + "-sic")
	title, _ := windows.UTF16PtrFromString(identifier + "-siw")
	window, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)))
	if window == 0 {
		return false
	}
	folder, _ := os.Getwd()
	// The older of the two formats: every v0.5 reads it.
	text := append([]byte(folder+"|"+strings.Join(os.Args, "|")), 0)
	message := struct {
		kind uintptr
		size uint32
		data *byte
	}{1542, uint32(len(text)), &text[0]}
	const copyData, seconds = 0x004A, 1000
	_, _, _ = user32.NewProc("SendMessageTimeoutW").Call(window, copyData, 0, uintptr(unsafe.Pointer(&message)), 0, 10*seconds, 0)
	return true
}
