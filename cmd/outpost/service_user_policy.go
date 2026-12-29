package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// windowsUserTasks is the narrow, injectable Task Scheduler boundary. Each
// mutating implementation must recheck the task principal immediately before
// changing it. The existing machine-wide task is never inferred to be ours.
type windowsUserTasks interface {
	inspect(name string) (windowsTaskState, error)
	create(name, sid, user, exe, legacy string) error
	disable(name, sid string) error
	enable(name, sid string) error
	start(name, sid string) error
	remove(name, sid string) error
}

type windowsTaskState struct {
	Exists      bool
	SID         string
	Interactive bool
	Managed     bool
	Enabled     bool
	Running     bool
}

var windowsSIDPattern = regexp.MustCompile(`(?i)^S-1-(?:[0-9]+-)*[0-9]+$`)

func windowsUserTaskName(sid string) (string, error) {
	if !windowsSIDPattern.MatchString(sid) {
		return "", errors.New("cannot identify your Windows account SID; your service was not changed")
	}
	return windowsTask + "-user-" + strings.ToUpper(sid), nil
}

// installWindowsUserTask keeps a running same-user legacy task alive while
// switching future starts. The new task's action waits for that old task's
// running instances before starting the new supervisor.
func installWindowsUserTask(tasks windowsUserTasks, sid, user, exe string) (string, error) {
	name, err := windowsUserTaskName(sid)
	if err != nil {
		return "", err
	}
	own, err := tasks.inspect(name)
	if err != nil {
		return "", fmt.Errorf("cannot inspect your service: %w", err)
	}
	if own.Exists && (!strings.EqualFold(own.SID, sid) || !own.Interactive || !own.Managed) {
		return "", fmt.Errorf("task %s is not your managed user service; it was left unchanged", name)
	}
	legacy, legacyErr := tasks.inspect(windowsTask)
	same := legacyErr == nil && legacy.Exists && legacy.Interactive && strings.EqualFold(legacy.SID, sid)
	notice := ""
	if legacyErr != nil {
		notice = "The existing outpost task could not be inspected and was left unchanged."
	} else if legacy.Exists && !same {
		notice = "The existing outpost task belongs to another user or is a system service; it was left unchanged."
	}
	if own.Exists && own.Enabled && same && legacy.Enabled {
		return "", errors.New("both your old and new service tasks are enabled; both were left unchanged")
	}
	created := false
	if !own.Exists {
		if err := tasks.create(name, sid, user, exe, windowsTask); err != nil {
			return "", err
		}
		created = true
	}
	legacyDisabled := false
	rollback := func(cause error) error {
		var failures []error
		if legacyDisabled {
			if err := tasks.enable(windowsTask, sid); err != nil {
				failures = append(failures, fmt.Errorf("restore old service: %w", err))
			}
		}
		if created {
			if err := tasks.remove(name, sid); err != nil {
				failures = append(failures, fmt.Errorf("remove new service: %w", err))
			}
		}
		return errors.Join(append([]error{cause}, failures...)...)
	}
	if same && legacy.Enabled {
		if err := tasks.disable(windowsTask, sid); err != nil {
			return "", rollback(err)
		}
		legacyDisabled = true
	}
	if !own.Enabled {
		if err := tasks.enable(name, sid); err != nil {
			return "", rollback(err)
		}
	}
	if same && legacy.Running {
		return "Your previous service is still running; the new task will take over after it stops.", nil
	}
	if !own.Running {
		if err := tasks.start(name, sid); err != nil {
			return "", rollback(err)
		}
	}
	return notice, nil
}
