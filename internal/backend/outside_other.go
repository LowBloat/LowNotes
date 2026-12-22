//go:build !windows

package backend

import "time"

// Linux and macOS need one notice for each folder or cgo, and list files fast.
type notice struct{}

func noticeOf(string) (notice, bool)   { return notice{}, false }
func (notice) wait(time.Duration) bool { return false }
func (notice) close()                  {}
