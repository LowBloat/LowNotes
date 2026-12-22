package backend

import (
	"time"

	"golang.org/x/sys/windows"
)

// notice tells that something changed in a folder or below it. One is enough for a
// whole vault, and its folders can still be renamed and deleted.
type notice windows.Handle

func noticeOf(root string) (notice, bool) {
	const changes = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE
	handle, err := windows.FindFirstChangeNotification(root, true, changes)
	return notice(handle), err == nil
}

// wait returns whether something changed, and is then ready for the next change.
func (n notice) wait(limit time.Duration) bool {
	event, err := windows.WaitForSingleObject(windows.Handle(n), uint32(limit.Milliseconds()))
	return err == nil && event == windows.WAIT_OBJECT_0 && windows.FindNextChangeNotification(windows.Handle(n)) == nil
}

func (n notice) close() { _ = windows.FindCloseChangeNotification(windows.Handle(n)) }
