package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The fake runner captures registration scripts without contacting a service manager.
func TestWindowsUserTasksHaveDistinctRegistrations(t *testing.T) {
	old := serviceCommand
	t.Cleanup(func() { serviceCommand = old })
	var tasks []string
	taskName := regexp.MustCompile(`-TaskName '([^']+)'`)
	serviceCommand = func(_ string, args ...string) *exec.Cmd {
		script := args[len(args)-1]
		if strings.Contains(script, "Register-ScheduledTask") {
			m := taskName.FindStringSubmatch(script)
			if len(m) != 2 {
				t.Fatalf("missing task name: %s", script)
			}
			tasks = append(tasks, m[1])
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsUserTaskRunnerHelper$")
		cmd.Env = append(os.Environ(), "OUTPOST_IDENTITY_FAKE=1")
		return cmd
	}
	for _, sid := range []string{"S-1-5-21-100-200-300-1001", "S-1-5-21-100-200-300-1002"} {
		name, err := windowsUserTaskName(sid)
		if err != nil {
			t.Fatal(err)
		}
		if err := serviceCommand("fake-task-runner", "-Command", renderWindowsUserLogonTask(`C:\outpost.exe`, sid, name)).Run(); err != nil {
			t.Fatal(err)
		}
	}
	if len(tasks) != 2 || tasks[0] == tasks[1] || tasks[0] == windowsTask || tasks[1] == windowsTask {
		t.Fatalf("two user registrations target %q; want distinct user task names", tasks)
	}
}

func TestWindowsUserTaskRunnerHelper(t *testing.T) {
	if os.Getenv("OUTPOST_IDENTITY_FAKE") == "1" {
		os.Exit(0)
	}
}
