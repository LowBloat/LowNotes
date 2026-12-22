//go:build !windows && !linux

package updates

import "os"

// Detect returns how LowNotes was installed.
func Detect() Policy { return newPolicy(Internal, false) }

func install(_ string, data []byte) (leave bool, err error) {
	program, err := os.Executable()
	if err != nil {
		return false, err
	}
	bundle, err := bundleOf(program)
	if err != nil {
		return false, err
	}
	return false, replaceBundle(bundle, data)
}
