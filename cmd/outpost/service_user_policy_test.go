package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeWindowsTasks struct {
	tasks map[string]windowsTaskState
	calls []string
	fail  string
}

func (f *fakeWindowsTasks) inspect(name string) (windowsTaskState, error) {
	f.calls = append(f.calls, "inspect "+name)
	return f.tasks[name], nil
}
func (f *fakeWindowsTasks) create(name, sid, user, exe, legacy string) error {
	f.calls = append(f.calls, "create "+name)
	if f.fail == "create" {
		return errors.New("create failed")
	}
	f.tasks[name] = windowsTaskState{Exists: true, SID: sid, Interactive: true, Managed: true}
	return nil
}
func (f *fakeWindowsTasks) disable(name, sid string) error {
	f.calls = append(f.calls, "disable "+name)
	if f.fail == "disable" {
		return errors.New("disable failed")
	}
	s := f.tasks[name]
	s.Enabled = false
	f.tasks[name] = s
	return nil
}
func (f *fakeWindowsTasks) enable(name, sid string) error {
	f.calls = append(f.calls, "enable "+name)
	if f.fail == "enable" && name != windowsTask {
		return errors.New("enable failed")
	}
	s := f.tasks[name]
	s.Enabled = true
	f.tasks[name] = s
	return nil
}
func (f *fakeWindowsTasks) start(name, sid string) error {
	f.calls = append(f.calls, "start "+name)
	return nil
}
func (f *fakeWindowsTasks) remove(name, sid string) error {
	f.calls = append(f.calls, "remove "+name)
	delete(f.tasks, name)
	return nil
}

func TestWindowsUserTaskMigrationKeepsRunningLegacy(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, err := windowsUserTaskName(sid)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: sid, Interactive: true, Enabled: true, Running: true}}}
	notice, err := installWindowsUserTask(f, sid, "user", "outpost.exe")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"inspect " + own, "inspect " + windowsTask, "create " + own, "disable " + windowsTask, "enable " + own}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls=%q want %q", f.calls, want)
	}
	if !f.tasks[windowsTask].Running || f.tasks[windowsTask].Enabled || !f.tasks[own].Enabled {
		t.Fatalf("wrong handover: %#v", f.tasks)
	}
	if !strings.Contains(notice, "running") {
		t.Fatalf("handover notice=%q", notice)
	}
}

func TestWindowsUserTaskLeavesForeignLegacy(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	f := &fakeWindowsTasks{tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: "S-1-5-21-100-200-300-1002", Interactive: true, Enabled: true, Running: true}}}
	before := f.tasks[windowsTask]
	notice, err := installWindowsUserTask(f, sid, "user", "outpost.exe")
	if err != nil {
		t.Fatal(err)
	}
	if f.tasks[windowsTask] != before {
		t.Fatal("foreign task changed")
	}
	for _, call := range f.calls {
		if call == "disable "+windowsTask || call == "remove "+windowsTask || call == "start "+windowsTask {
			t.Fatalf("foreign task operation %q", call)
		}
	}
	if !f.tasks[own].Enabled || !strings.Contains(notice, "another user") {
		t.Fatalf("notice=%q own=%+v", notice, f.tasks[own])
	}
}

func TestWindowsUserTaskRollsBackHandover(t *testing.T) {
	const sid = "S-1-5-21-100-200-300-1001"
	own, _ := windowsUserTaskName(sid)
	f := &fakeWindowsTasks{fail: "enable", tasks: map[string]windowsTaskState{windowsTask: {Exists: true, SID: sid, Interactive: true, Enabled: true, Running: true}}}
	if _, err := installWindowsUserTask(f, sid, "user", "outpost.exe"); err == nil {
		t.Fatal("expected enable failure")
	}
	if !f.tasks[windowsTask].Enabled || !f.tasks[windowsTask].Running || f.tasks[own].Exists {
		t.Fatalf("handover failed to roll back: %#v", f.tasks)
	}
}
