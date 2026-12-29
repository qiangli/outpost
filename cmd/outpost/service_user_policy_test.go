package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeWindowsTasks struct {
	tasks           map[string]windowsTaskState
	calls           []string
	inspectError    string
	failAction      string
	programs        map[string]string
	runningPrograms map[string]string
}

func (f *fakeWindowsTasks) inspect(n string) (windowsTaskState, error) {
	f.calls = append(f.calls, "inspect "+n)
	if n == f.inspectError {
		return windowsTaskState{}, errors.New("unavailable")
	}
	return f.tasks[n], nil
}
func (f *fakeWindowsTasks) create(n, s, u, e string) error {
	f.calls = append(f.calls, "create "+n)
	if f.failAction == "create" {
		return errors.New("create failed")
	}
	v := f.tasks[n]
	v.Exists = true
	v.SID = s
	v.Interactive = true
	f.tasks[n] = v
	if f.programs == nil {
		f.programs = make(map[string]string)
	}
	f.programs[n] = e
	return nil
}
func (f *fakeWindowsTasks) start(n, s string) error {
	f.calls = append(f.calls, "start "+n)
	if f.failAction == "start" {
		return errors.New("start failed")
	}
	v := f.tasks[n]
	v.Running = true
	f.tasks[n] = v
	if f.runningPrograms == nil {
		f.runningPrograms = make(map[string]string)
	}
	f.runningPrograms[n] = f.programs[n]
	return nil
}
func (f *fakeWindowsTasks) stop(n, s string) error {
	f.calls = append(f.calls, "stop "+n)
	v := f.tasks[n]
	v.Running = false
	f.tasks[n] = v
	delete(f.runningPrograms, n)
	return nil
}
func (f *fakeWindowsTasks) remove(n, s string) error {
	f.calls = append(f.calls, "remove "+n)
	delete(f.tasks, n)
	return nil
}
func TestWindowsUserTaskSelection(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	for _, tc := range []struct {
		name         string
		legacy       windowsTaskState
		inspectError string
		both         bool
		want, notice string
	}{
		{name: "same user", legacy: windowsTaskState{Exists: true, SID: sid, Interactive: true, Running: true}, want: windowsTask},
		{name: "no legacy", want: own},
		{name: "other user", legacy: windowsTaskState{Exists: true, SID: "S-1-5-21-9", Interactive: true}, want: own, notice: "another user"},
		{name: "unknown", legacy: windowsTaskState{Exists: true}, want: own, notice: "could not be identified"},
		{name: "inspection error", inspectError: windowsTask, want: own, notice: "could not be identified"},
		{name: "both", legacy: windowsTaskState{Exists: true, SID: sid, Interactive: true}, both: true, want: windowsTask, notice: "outpost service uninstall --user --task-name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: tc.legacy}, inspectError: tc.inspectError}
			if tc.both {
				f.tasks[own] = windowsTaskState{Exists: true, SID: sid, Interactive: true, Running: true}
			}
			before := f.tasks[windowsTask]
			notice, err := installWindowsUserTask(f, sid, "user", "outpost.exe")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(notice, tc.notice) {
				t.Fatalf("notice %q", notice)
			}
			if tc.want == own && f.tasks[windowsTask] != before {
				t.Fatal("other task changed")
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "create ") && c != "create "+tc.want {
					t.Fatal(c)
				}
				if strings.HasPrefix(c, "start ") && c != "start "+tc.want {
					t.Fatal(c)
				}
			}
		})
	}
}

func TestWindowsUserInstallRenewsRunningTask(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	for _, legacyOwn := range []bool{true, false} {
		f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: "S-1-5-21-9", Interactive: true, Running: true}, own: {Exists: true, SID: sid, Interactive: true, Running: true}}}
		if legacyOwn {
			f.tasks[windowsTask] = windowsTaskState{Exists: true, SID: sid, Interactive: true}
		}
		_, err := installWindowsUserTask(f, sid, "user", "new.exe")
		if err != nil {
			t.Fatal(err)
		}
		selected := own
		if legacyOwn {
			selected = windowsTask
		}
		joined := strings.Join(f.calls, ",")
		if !strings.Contains(joined, "stop "+own) || !strings.Contains(joined, "create "+selected+",start "+selected) {
			t.Fatalf("renewal calls: %s", joined)
		}
		if !legacyOwn && strings.Contains(joined, "stop "+windowsTask+",") {
			t.Fatalf("stopped another user's task: %s", joined)
		}
		if !f.tasks[selected].Running || f.runningPrograms[selected] != "new.exe" || (legacyOwn && f.tasks[own].Running) {
			t.Fatalf("wrong running tasks: %+v", f.tasks)
		}
	}
}

func TestWindowsUserInstallPreflight(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	for _, force := range []bool{false, true} {
		f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{}}
		called := false
		_, err := installWindowsUserTaskWithPreflight(f, sid, "user", "new.exe", func(stop func() error) error {
			called = true
			var stopErr error
			err := reconcileServiceRegistration(installOpts{Force: force}, func() bool { return true }, func(installOpts) { stopErr = stop() }, func(time.Duration) {})
			if stopErr != nil {
				return stopErr
			}
			return err
		})
		if !called || (err == nil) != force {
			t.Fatalf("force=%v called=%v err=%v calls=%v", force, called, err, f.calls)
		}
		joined := strings.Join(f.calls, ",")
		if strings.Contains(joined, "create ") != force {
			t.Fatalf("force=%v calls=%s", force, joined)
		}
	}
}

func TestWindowsUserTaskStartDoesNotDuplicateRunningOther(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{own: {Exists: true, SID: sid, Interactive: true, Running: true}}}
	if err := startWindowsUserTask(f, sid, windowsTask); err == nil {
		t.Fatal("expected running other task to prevent start")
	}
	for _, call := range f.calls {
		if strings.HasPrefix(call, "start ") {
			t.Fatal(call)
		}
	}
}

func TestWindowsUserTaskActionsSelectOwnedRegistration(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	for _, same := range []bool{true, false} {
		for _, action := range []string{"status", "start", "stop", "remove"} {
			f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: "S-1-5-21-9", Interactive: true}, own: {Exists: true, SID: sid, Interactive: true}}}
			want := own
			if same {
				f.tasks[windowsTask] = windowsTaskState{Exists: true, SID: sid, Interactive: true}
				want = windowsTask
			}
			before := f.tasks[windowsTask]
			name, _, _, err := actOnWindowsUserTask(f, sid, action, "")
			if err != nil {
				t.Fatalf("%s: %v", action, err)
			}
			if name != want {
				t.Fatalf("%s selected %s, want %s", action, name, want)
			}
			if !same && f.tasks[windowsTask] != before {
				t.Fatalf("%s changed another user's task", action)
			}
		}
	}
}

func TestWindowsUserStopReportsOtherRunning(t *testing.T) {
	const sid = "S-1-5-21-1001"
	own, _ := windowsUserTaskName(sid)
	f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: sid, Interactive: true, Running: true}, own: {Exists: true, SID: sid, Interactive: true, Running: true}}}
	_, notice, _, err := actOnWindowsUserTask(f, sid, "stop", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notice, "still running") || !strings.Contains(notice, "outpost service uninstall --user --task-name "+own) {
		t.Fatalf("notice: %q", notice)
	}
}

func TestWindowsUserInstallFailureAfterStopReportsRecovery(t *testing.T) {
	const sid = "S-1-5-21-1001"
	for _, action := range []string{"create", "start"} {
		t.Run(action, func(t *testing.T) {
			f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: sid, Interactive: true, Running: true}}, failAction: action}
			_, err := installWindowsUserTask(f, sid, "user", "new.exe")
			if err == nil || !strings.Contains(err.Error(), "stopped") || !strings.Contains(err.Error(), "outpost service install --user") {
				t.Fatalf("error: %v", err)
			}
		})
	}
}
