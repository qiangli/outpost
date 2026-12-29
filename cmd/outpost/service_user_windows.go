//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
	"os/user"
	"strings"
)

type schedulerTasks struct{}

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
		return fmt.Errorf("per-user service must run as the current user %q", current)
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
	notice, err := installWindowsUserTask(schedulerTasks{}, sid, account, self)
	if notice != "" {
		fmt.Println(notice)
	}
	if err != nil {
		return err
	}
	fmt.Println("registered your Task Scheduler service")
	return nil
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
