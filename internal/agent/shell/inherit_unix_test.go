//go:build unix

package shell

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSSHChildDescriptors(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "bashy-fixture")
	if out, err := exec.Command("go", "build", "-o", binary, "./testdata/fds").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Setenv("OUTPOST_BASHY_BIN", binary)
	for _, mode := range []string{"exec", "pty"} {
		t.Run(mode, func(t *testing.T) {
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			for _, minFD := range []int{3, 42} {
				fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD, minFD)
				if err != nil {
					t.Fatal(err)
				}
				defer unix.Close(fd)
				defer func() {
					if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil {
						t.Errorf("daemon fd %d: %v", fd, err)
					}
				}()
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var out bytes.Buffer
			if mode == "exec" {
				code, err := RunCommand(ctx, "list", nil, &out, &out, nil)
				if err != nil || code != 0 {
					t.Fatalf("exec: %d %v %s", code, err, out.String())
				}
			} else {
				s, err := NewSession(SessionOptions{})
				if err != nil {
					t.Fatal(err)
				}
				drain := newPtyDrain(s.Master())
				defer drain.stop()
				defer s.Close()
				done := make(chan uint32, 1)
				go func() { done <- s.RunOnce(ctx, "pty") }()
				if !drain.waitFor("]", 3*time.Second) {
					t.Fatalf("pty output: %q", drain.snapshot())
				}
				out.WriteString(drain.snapshot())
				if _, err := s.Master().Write([]byte("\n")); err != nil {
					t.Fatal(err)
				}
				if code := <-done; code != 0 {
					t.Fatalf("pty: %d", code)
				}
			}
			if got := strings.TrimSpace(out.String()); got != "[0 1 2]" {
				t.Fatalf("inherited %s, want [0 1 2]", got)
			}
		})
	}
}
