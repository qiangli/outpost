//go:build windows

package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The helper is this test binary: as "parent" it starts a "child" copy of
// itself, writes the child's pid, and waits; as "child" it only waits. That
// is the shape of bashy supervisord running a unit.
func TestTreeHelper(t *testing.T) {
	switch os.Getenv("SUP_TREE_HELPER") {
	case "parent":
		c := exec.Command(os.Args[0], "-test.run=^TestTreeHelper$")
		c.Env = append(os.Environ(), "SUP_TREE_HELPER=child")
		if err := c.Start(); err != nil {
			os.Exit(3)
		}
		_ = os.WriteFile(os.Getenv("SUP_TREE_PIDFILE"), []byte(strconv.Itoa(c.Process.Pid)), 0o644)
		time.Sleep(time.Hour)
	case "child":
		time.Sleep(time.Hour)
	case "supervisor":
		// A supervisor whose own process is ended from outside, as
		// `schtasks /end` ends outpost's init.
		p := &Program{
			Name:     "monitor",
			Path:     os.Args[0],
			Args:     []string{"-test.run=^TestTreeHelper$"},
			Env:      append(os.Environ(), "SUP_TREE_HELPER=parent"),
			KillTree: true,
		}
		_ = New(p).Run(context.Background())
	default:
		t.Skip("helper process")
	}
}

// runTree supervises one helper parent until its grandchild is up, stops the
// supervisor, and reports whether the grandchild outlived the stop.
func runTree(t *testing.T, killTree bool) (grandchildAlive bool) {
	t.Helper()
	pidfile := filepath.Join(t.TempDir(), "child.pid")
	p := &Program{
		Name:     "monitor",
		Path:     os.Args[0],
		Args:     []string{"-test.run=^TestTreeHelper$"},
		Env:      append(os.Environ(), "SUP_TREE_HELPER=parent", "SUP_TREE_PIDFILE="+pidfile),
		KillTree: killTree,
	}
	m := New(p)
	m.grace = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()

	var pid int
	deadline := time.Now().Add(20 * time.Second)
	for pid == 0 && time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidfile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		cancel()
		t.Fatal("helper never started its child")
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		cancel()
		t.Fatalf("open grandchild %d: %v", pid, err)
	}
	defer windows.CloseHandle(h)

	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("supervisor did not stop")
	}
	ev, _ := windows.WaitForSingleObject(h, 5000)
	if ev == uint32(windows.WAIT_TIMEOUT) {
		_ = windows.TerminateProcess(h, 1)
		return true
	}
	return false
}

// TestKillTreeEndsDescendants: stopping a KillTree program ends its whole
// tree. Without it Windows orphans the grandchild, which is how bashy
// supervisord's units outlived outpost's init (todo 80eb1f4c).
func TestKillTreeEndsDescendants(t *testing.T) {
	if alive := runTree(t, false); !alive {
		t.Fatal("without KillTree the grandchild ended too; the test no longer shows the orphaning it guards against")
	}
	if alive := runTree(t, true); alive {
		t.Fatal("KillTree stop left the grandchild running")
	}
}

// TestKillTreeEndsWithTheSupervisor: when the supervisor process itself is
// terminated (the scheduled task ended), the job's last handle closes and
// the monitor's whole tree ends with it instead of running on as orphans.
func TestKillTreeEndsWithTheSupervisor(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "child.pid")
	sup := exec.Command(os.Args[0], "-test.run=^TestTreeHelper$")
	sup.Env = append(os.Environ(), "SUP_TREE_HELPER=supervisor", "SUP_TREE_PIDFILE="+pidfile)
	if err := sup.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	deadline := time.Now().Add(20 * time.Second)
	for pid == 0 && time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidfile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pid == 0 {
		_ = sup.Process.Kill()
		t.Fatal("supervised helper never started its child")
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = sup.Process.Kill()
		t.Fatalf("open grandchild %d: %v", pid, err)
	}
	defer windows.CloseHandle(h)
	_ = sup.Process.Kill() // TerminateProcess, as schtasks /end does
	_, _ = sup.Process.Wait()
	ev, _ := windows.WaitForSingleObject(h, 5000)
	if ev == uint32(windows.WAIT_TIMEOUT) {
		_ = windows.TerminateProcess(h, 1)
		t.Fatal("grandchild outlived its terminated supervisor")
	}
}
