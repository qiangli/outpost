package main

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type windowsUserTasks interface {
	inspect(name string) (windowsTaskState, error)
	create(name, sid, user, exe string) error
	start(name, sid string) error
	stop(name, sid string) error
	remove(name, sid string) error
}
type windowsTaskState struct {
	Exists      bool
	SID         string
	Interactive bool
	Running     bool
}

var windowsSIDPattern = regexp.MustCompile(`(?i)^S-1-(?:[0-9]+-)*[0-9]+$`)

func windowsUserTaskName(sid string) (string, error) {
	if !windowsSIDPattern.MatchString(sid) {
		return "", errors.New("cannot identify your Windows account SID; your service was not changed")
	}
	return windowsTask + "-user-" + strings.ToUpper(sid), nil
}
func selectWindowsUserTask(tasks windowsUserTasks, sid string) (name, notice string, err error) {
	own, err := windowsUserTaskName(sid)
	if err != nil {
		return "", "", err
	}
	legacy, legacyErr := tasks.inspect(windowsTask)
	same := legacyErr == nil && legacy.Exists && legacy.Interactive && strings.EqualFold(legacy.SID, sid)
	if same {
		other, e := tasks.inspect(own)
		if e != nil {
			return "", "", fmt.Errorf("cannot inspect your other service: %w", e)
		}
		if other.Exists && other.Interactive && strings.EqualFold(other.SID, sid) {
			notice = fmt.Sprintf("A second registration %q exists. Remove it with: outpost service uninstall --user --task-name %s", own, own)
		}
		return windowsTask, notice, nil
	}
	if legacyErr != nil || (legacy.Exists && legacy.SID == "") {
		notice = "The existing outpost task could not be identified and was left unchanged."
	} else if legacy.Exists {
		notice = "The existing outpost task belongs to another user or is a system service; it was left unchanged."
	}
	state, err := tasks.inspect(own)
	if err != nil {
		return "", notice, fmt.Errorf("cannot inspect your service: %w", err)
	}
	if state.Exists && (!state.Interactive || !strings.EqualFold(state.SID, sid)) {
		return "", notice, fmt.Errorf("task %s is not your user service; it was left unchanged", own)
	}
	return own, notice, nil
}
func installWindowsUserTask(tasks windowsUserTasks, sid, user, exe string) (string, error) {
	return installWindowsUserTaskWithPreflight(tasks, sid, user, exe, func(stop func() error) error { return stop() })
}

func installWindowsUserTaskWithPreflight(tasks windowsUserTasks, sid, user, exe string, preflight func(func() error) error) (string, error) {
	name, notice, err := selectWindowsUserTask(tasks, sid)
	if err != nil {
		return notice, err
	}
	own, _ := windowsUserTaskName(sid)
	stopped := false
	recovery := func(err error) error {
		if err != nil && stopped {
			return fmt.Errorf("%w; a running service was stopped and is stopped now; fix the cause and run outpost service install --user to start it again", err)
		}
		return err
	}
	err = preflight(func() error {
		for _, candidate := range []string{windowsTask, own} {
			state, err := tasks.inspect(candidate)
			if err != nil {
				// An inaccessible legacy task may belong to someone else.
				if candidate == windowsTask && name != windowsTask {
					continue
				}
				return err
			}
			if state.Exists && state.Interactive && strings.EqualFold(state.SID, sid) && state.Running {
				if err := tasks.stop(candidate, sid); err != nil {
					return err
				}
				stopped = true
			}
		}
		return nil
	})
	if err != nil {
		return notice, recovery(err)
	}
	if err = tasks.create(name, sid, user, exe); err != nil {
		return notice, recovery(err)
	}
	err = tasks.start(name, sid)
	if err != nil {
		err = fmt.Errorf("task registered but not started; start it with outpost service start: %w", err)
	}
	return notice, recovery(err)
}

func startWindowsUserTask(tasks windowsUserTasks, sid, name string) error {
	if name == windowsTask {
		own, _ := windowsUserTaskName(sid)
		other, err := tasks.inspect(own)
		if err != nil {
			return err
		}
		if other.Exists && other.Interactive && strings.EqualFold(other.SID, sid) && other.Running {
			return errors.New("your other service registration is already running; no second copy was started")
		}
	}
	return tasks.start(name, sid)
}

func actOnWindowsUserTask(tasks windowsUserTasks, sid, action, explicit string) (name, notice string, state windowsTaskState, err error) {
	name, notice, err = selectWindowsUserTask(tasks, sid)
	if err != nil {
		return
	}
	if explicit != "" {
		own, _ := windowsUserTaskName(sid)
		if action != "remove" || explicit != own {
			err = errors.New("only your SID-named registration can be removed explicitly")
			return
		}
		name = own
	}
	switch action {
	case "remove":
		err = tasks.remove(name, sid)
	case "start":
		err = startWindowsUserTask(tasks, sid, name)
	case "stop":
		if name == windowsTask {
			own, _ := windowsUserTaskName(sid)
			other, e := tasks.inspect(own)
			if e != nil {
				err = e
				return
			}
			if other.Exists && other.Interactive && strings.EqualFold(other.SID, sid) && other.Running {
				notice = fmt.Sprintf("Your second registration %q is still running. Remove it with: outpost service uninstall --user --task-name %s", own, own)
			}
		}
		err = tasks.stop(name, sid)
	case "status":
		state, err = tasks.inspect(name)
	default:
		err = fmt.Errorf("unknown service action %q", action)
	}
	return
}
