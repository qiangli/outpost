//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os/user"
	"strings"
	"time"

	"github.com/qiangli/outpost/internal/agent/postinstall"
	"github.com/spf13/cobra"
)

type schedulerTasks struct{}

type trackedUserTasks struct {
	windowsUserTasks
	stopped bool
}

func (t *trackedUserTasks) stop(name, sid string) error {
	if err := t.windowsUserTasks.stop(name, sid); err != nil {
		return err
	}
	t.stopped = true
	return nil
}

func psRun(script string) ([]byte, error) {
	out, err := serviceCommand(psExe, "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("Task Scheduler: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}
func (schedulerTasks) inspect(name string) (windowsTaskState, error) {
	script := fmt.Sprintf(`$ErrorActionPreference='Stop'; $t=Get-ScheduledTask -TaskName '%s' -ErrorAction SilentlyContinue; if ($t) { $sid=''; try { if ($t.Principal.UserId -match '^S-1-') { $sid=(New-Object Security.Principal.SecurityIdentifier($t.Principal.UserId)).Value } else { $sid=(New-Object Security.Principal.NTAccount($t.Principal.UserId)).Translate([Security.Principal.SecurityIdentifier]).Value } } catch {}; @{Exists=$true; SID=$sid; Interactive=($t.Principal.LogonType -eq 'Interactive'); Running=($t.State -eq 'Running')} | ConvertTo-Json -Compress } else { '{}' }`, psString(name))
	out, err := psRun(script)
	if err != nil {
		return windowsTaskState{}, err
	}
	var state windowsTaskState
	err = json.Unmarshal(out, &state)
	return state, err
}

// Guard every mutation in the same PowerShell process immediately before the operation.
func taskGuard(name, sid string, allowMissing bool) string {
	missing := "throw 'task not found'"
	if allowMissing {
		missing = ""
	}
	return fmt.Sprintf(`$ErrorActionPreference='Stop'; $t=Get-ScheduledTask -TaskName '%s' -ErrorAction SilentlyContinue; if($t) { if ($t.Principal.UserId -match '^S-1-') { $s=(New-Object Security.Principal.SecurityIdentifier($t.Principal.UserId)).Value } else { $s=(New-Object Security.Principal.NTAccount($t.Principal.UserId)).Translate([Security.Principal.SecurityIdentifier]).Value };  if($s -ne '%s' -or $t.Principal.LogonType -ne 'Interactive') { throw 'task belongs to another user or is not an interactive user task' } } else { %s }; `, psString(name), psString(sid), missing)
}
func (schedulerTasks) create(name, sid, user, exe string) error {
	_, err := psRun(taskGuard(name, sid, true) + renderWindowsUserLogonTask(exe, user, name))
	return err
}
func (schedulerTasks) start(name, sid string) error {
	_, err := psRun(taskGuard(name, sid, false) + fmt.Sprintf("Start-ScheduledTask -TaskName '%s'", psString(name)))
	return err
}
func (schedulerTasks) stop(name, sid string) error {
	_, err := psRun(taskGuard(name, sid, false) + fmt.Sprintf("Stop-ScheduledTask -TaskName '%s'", psString(name)))
	return err
}
func (schedulerTasks) remove(name, sid string) error {
	_, err := psRun(taskGuard(name, sid, false) + fmt.Sprintf("Unregister-ScheduledTask -TaskName '%s' -Confirm:$false", psString(name)))
	return err
}
func currentWindowsSID() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	if _, err = windowsUserTaskName(u.Uid); err != nil {
		return "", err
	}
	return u.Uid, nil
}
func installWindowsPerUser(opts installOpts, self, current, account string) error {
	if !sameOSUser(account, current) {
		return runAsDeniedError(account, current, postinstall.ShellCommand("windows", serviceInstallRetry(self, opts)))
	}
	sid, err := currentWindowsSID()
	if err != nil {
		return err
	}
	if opts.DryRun {
		name, notice, e := selectWindowsUserTask(schedulerTasks{}, sid)
		if e != nil {
			return e
		}
		fmt.Println(notice)
		fmt.Println(renderWindowsUserLogonTask(self, account, name))
		return nil
	}
	tasks := &trackedUserTasks{windowsUserTasks: schedulerTasks{}}
	notice, err := installWindowsUserTaskWithPreflight(tasks, sid, account, self, func(stop func() error) error {
		var stopErr error
		err := reconcileServiceRegistration(opts, daemonRunning, func(installOpts) {
			stopErr = stop()
			if stopErr == nil && tasks.stopped {
				stopErr = stopOwnWindowsDaemon(self, sid)
			}
		}, time.Sleep)
		if stopErr != nil {
			return stopErr
		}
		return err
	})
	if notice != "" {
		fmt.Println(notice)
	}
	if err != nil {
		if accessDenied(err.Error()) {
			return fmt.Errorf("access denied: your Windows service could not be registered or started: %w", err)
		}
		return err
	}
	fmt.Println("registered your Task Scheduler service")
	return nil
}

// The pid file is normally per user, but may be redirected. Check its process
// owner before invoking stop so a redirected file cannot stop another account.
func stopOwnWindowsDaemon(self, sid string) error {
	path, err := pidFilePath()
	if err != nil {
		return err
	}
	script := fmt.Sprintf(`$ErrorActionPreference='Stop'; $p='%s'; if (Test-Path -LiteralPath $p) { $id=0; if (-not [int]::TryParse((Get-Content -LiteralPath $p -Raw).Trim(), [ref]$id)) { throw 'invalid daemon pid' }; $proc=Get-CimInstance Win32_Process -Filter "ProcessId=$id"; if ($proc) { $owner=Invoke-CimMethod -InputObject $proc -MethodName GetOwnerSid; if ($owner.Sid -ne '%s') { throw 'daemon belongs to another user' }; & '%s' stop; if ($LASTEXITCODE -ne 0) { throw 'daemon stop failed' } } }`, psString(path), psString(sid), psString(self))
	_, err = psRun(script)
	return err
}
func windowsUserAction(action, explicit string) error {
	sid, err := currentWindowsSID()
	if err != nil {
		return err
	}
	name, notice, state, err := actOnWindowsUserTask(schedulerTasks{}, sid, action, explicit)
	if notice != "" {
		fmt.Println(notice)
	}
	if action == "status" && err == nil {
		fmt.Printf("Task Scheduler task %q: registered=%t running=%t\n", name, state.Exists, state.Running)
	}
	return err
}

func init() {
	addPlatformServiceCommands = func(cmd *cobra.Command) {
		for _, action := range []string{"start", "stop"} {
			action := action
			cmd.AddCommand(&cobra.Command{Use: action, Short: action + " your per-user service", RunE: func(*cobra.Command, []string) error { return windowsUserAction(action, "") }})
		}
	}
}
