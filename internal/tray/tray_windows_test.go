//go:build windows

package tray

import (
	"testing"
	"unsafe"
)

func TestNotifyIconDataLayout(t *testing.T) {
	want := uintptr(956)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want = 976
	}
	if got := unsafe.Sizeof(notifyIconData{}); got != want {
		t.Fatalf("NOTIFYICONDATAW size = %d, want %d", got, want)
	}
}

func TestCopyUTF16(t *testing.T) {
	buf := [4]uint16{1, 2, 3, 4}
	copyUTF16(buf[:], "ab")
	if buf[0] != 'a' || buf[1] != 'b' || buf[2] != 0 || buf[3] != 0 {
		t.Fatalf("unexpected buffer: %v", buf)
	}

	long := make([]uint16, 8)
	copyUTF16(long, "abcdefghij")
	if long[len(long)-1] != 0 {
		t.Fatal("string must be NUL terminated")
	}
	if long[0] != 'a' || long[6] != 'g' {
		t.Fatalf("string must be truncated to fit: %v", long)
	}
}
