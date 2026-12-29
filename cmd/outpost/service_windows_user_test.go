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
// place of PowerShell and answers by the script it was handed. Registration is
// always refused as Task Scheduler does; the elevation answer and the other
// account that holds the task come from the environment.
func TestServiceCommandHelper(t *testing.T) {
	script := os.Getenv("OUTPOST_TEST_SERVICE_SCRIPT")
	if script == "" {
		t.Skip("helper process only")
	}
	switch {
	case strings.Contains(script, "Register-ScheduledTask"):
		fmt.Fprintln(os.Stderr, "Register-ScheduledTask : Access is denied.")
		os.Exit(1)
	case strings.Contains(script, "ConvertTo-Json"):
		fmt.Println(`{}`)
	case strings.Contains(script, "Principal.UserId"):
		fmt.Println(os.Getenv("OUTPOST_TEST_SERVICE_OWNER"))
	case strings.Contains(script, "IsInRole"):
		fmt.Println(os.Getenv("OUTPOST_TEST_SERVICE_ADMIN"))
	}
	os.Exit(0)
}

// fakeServiceCommand routes every service-manager call to the helper and
// returns a count of registration attempts. elevated is what the fake
// IsInRole check answers; owner the account the fake task belongs to.
func fakeServiceCommand(t *testing.T, elevated bool, owner string) *int {
	t.Helper()
	oldCommand := serviceCommand
	t.Cleanup(func() { serviceCommand = oldCommand })
	registered := new(int)
	serviceCommand = func(_ string, args ...string) *exec.Cmd {
		script := args[len(args)-1]
		if strings.Contains(script, "Register-ScheduledTask") {
			*registered++
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestServiceCommandHelper$")
		cmd.Env = append(os.Environ(), "OUTPOST_TEST_SERVICE_SCRIPT="+script,
			"OUTPOST_TEST_SERVICE_OWNER="+owner, fmt.Sprintf("OUTPOST_TEST_SERVICE_ADMIN=%t", elevated))
		return cmd
	}
	t.Setenv("OUTPOST_ADMIN_ADDR", "127.0.0.1:1") // no daemon to take over
	return registered
}

// Registering the service to run as another OS user from an account that is
// not elevated fails with access denied before Task Scheduler is asked: the
// error names the account to run the command as and says why, and the
// registration call never runs.
func TestWindowsServiceInstallRefusesAnotherUserUnelevated(t *testing.T) {
	registered := fakeServiceCommand(t, false, "")
	err := installService(installOpts{RunAs: `EXAMPLE\Avery`})
	if err == nil {
		t.Fatal("another OS user was registered from an account that is not elevated")
	}
	for _, want := range []string{"access denied", `run this as EXAMPLE\Avery`, "only its own service", "service install --user"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
	if *registered != 0 {
		t.Fatalf("registration call ran %d time(s) after access denial", *registered)
	}
}

// An elevated administrator may register the service for another account
// (how a standard user's system service is installed), so that registration
// is attempted; when Task Scheduler itself refuses, the error still names the
// account to run the command as.
func TestWindowsServiceInstallDeniedSaysRunAsOwner(t *testing.T) {
	for _, tt := range []struct {
		name  string
		opts  installOpts
		owner string
	}{
		{"system task held by another account", installOpts{System: true}, `EXAMPLE\Avery`},
		{"elevated, system, for another account", installOpts{System: true, RunAs: `EXAMPLE\Avery`}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registered := fakeServiceCommand(t, true, tt.owner)
			err := installService(tt.opts)
			if err == nil {
				t.Fatal("a denied registration reported success")
			}
			if *registered != 1 {
				t.Fatalf("registration attempted %d times, want 1", *registered)
			}
			for _, want := range []string{"access denied", `run this as EXAMPLE\Avery`, "service install"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error missing %q:\n%v", want, err)
				}
			}
		})
	}
}

func TestWindowsUserServiceDeniedDoesNotSuggestElevation(t *testing.T) {
	registered := fakeServiceCommand(t, true, `EXAMPLE\Avery`)
	err := installService(installOpts{})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "access denied") || strings.Contains(strings.ToLower(err.Error()), "elevat") || *registered != 1 {
		t.Fatalf("registered=%d err=%v", *registered, err)
	}
}
