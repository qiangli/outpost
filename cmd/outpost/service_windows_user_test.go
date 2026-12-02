//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"testing"
)

// A workgroup ssh session can report USERDOMAIN=WORKGROUP; the task principal
// must still be the token's own account so Task Scheduler can resolve it.
func TestWindowsUserIDUsesTokenAccount(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skipf("no token account: %v", err)
	}
	t.Setenv("USERDOMAIN", "WORKGROUP")
	if got := windowsUserID(); got != u.Username {
		t.Fatalf("windowsUserID() = %q, want token account %q", got, u.Username)
	}
}

// TestServiceCommandHelper is the faked Task Scheduler: it is re-executed in
// place of PowerShell and answers by the script it was handed.
func TestServiceCommandHelper(t *testing.T) {
	script := os.Getenv("OUTPOST_TEST_SERVICE_SCRIPT")
	if script == "" {
		t.Skip("helper process only")
	}
	switch {
	case strings.Contains(script, "Register-ScheduledTask"):
		fmt.Fprintln(os.Stderr, "Register-ScheduledTask : Access is denied.")
		os.Exit(1)
	case strings.Contains(script, "Principal.UserId"):
		fmt.Println(os.Getenv("OUTPOST_TEST_SERVICE_OWNER"))
	case strings.Contains(script, "IsInRole"):
		fmt.Println("True")
	}
	os.Exit(0)
}

// A task another account registered cannot be replaced from this one. With the
// registration call faked to answer as Task Scheduler does, the error must name
// the account to run the command as, and say why.
func TestWindowsServiceInstallDeniedSaysRunAsOwner(t *testing.T) {
	oldCommand := serviceCommand
	t.Cleanup(func() { serviceCommand = oldCommand })
	registered := 0
	serviceCommand = func(_ string, args ...string) *exec.Cmd {
		script := args[len(args)-1]
		if strings.Contains(script, "Register-ScheduledTask") {
			registered++
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestServiceCommandHelper$")
		cmd.Env = append(os.Environ(), "OUTPOST_TEST_SERVICE_SCRIPT="+script, `OUTPOST_TEST_SERVICE_OWNER=EXAMPLE\Avery`)
		return cmd
	}
	t.Setenv("OUTPOST_ADMIN_ADDR", "127.0.0.1:1") // no daemon to take over
	for _, opts := range []installOpts{{}, {System: true}, {System: true, RunAs: `EXAMPLE\Avery`}} {
		registered = 0
		err := installService(opts)
		if err == nil {
			t.Fatalf("%+v: a denied registration reported success", opts)
		}
		if registered != 1 {
			t.Fatalf("%+v: registration attempted %d times, want 1", opts, registered)
		}
		for _, want := range []string{"access denied", `run this as EXAMPLE\Avery`, "service install"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%+v: error missing %q:\n%v", opts, want, err)
			}
		}
	}
}
