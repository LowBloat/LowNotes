package mcplink

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestOnlyThisUserMayOpenThePipe(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	listener, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if second, err := Listen(); err == nil {
		second.Close()
		t.Error("another process could take the name too")
	}
	go func() { _, _ = listener.Accept() }()
	conn, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	user, err := userOf(windows.GetCurrentProcessToken())
	if err != nil {
		t.Fatal(err)
	}
	security, err := windows.GetSecurityInfo(windows.Handle(conn.(interface{ Fd() uintptr }).Fd()), windows.SE_KERNEL_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	// Windows writes some users, such as the first administrator, with two letters.
	allowed, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user + ")")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := security.String(), allowed.String(); got != want {
		t.Errorf("%s instead of %s", got, want)
	}
}
