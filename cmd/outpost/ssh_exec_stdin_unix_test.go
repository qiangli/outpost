//go:build unix

package main

import (
	"bytes"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A program may start the command with an open socket as its input. It must
// neither wait on that socket nor drop the input in silence.
func TestReadExecStdinSocketSaysInputIsNotSent(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	in, peer := os.NewFile(uintptr(fds[0]), "in"), os.NewFile(uintptr(fds[1]), "peer")
	defer in.Close()
	defer peer.Close()
	var notice bytes.Buffer
	data, err := readExecStdin(in, &notice, 1<<20, time.Hour)
	if err != nil || data != nil {
		t.Fatalf("data=%q err=%v", data, err)
	}
	if !strings.Contains(notice.String(), "not sent") || !strings.Contains(notice.String(), "-n") {
		t.Fatalf("notice = %q", notice.String())
	}
}
