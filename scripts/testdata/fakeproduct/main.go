// Command fakeproduct stands in for bashy.exe and outpost.exe in
// scripts/install_test.ps1. Built as outpost.exe it reports the version it was
// linked with and, as a daemon or supervisor, runs until it is killed. Built as
// bashy.exe it is the product installer: it records its call and installs the
// outpost.exe beside it. Like the real one, it cannot upgrade an outpost it
// finds in the directory while it cannot tell whether that outpost is running.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var version = "unknown" // -ldflags "-X main.version=..."

func record(name, line string) {
	f, err := os.OpenFile(filepath.Join(os.Getenv("FIXTURE"), name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	fmt.Fprintln(f, line)
}

func main() {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	args := os.Args[1:]
	if strings.HasPrefix(strings.ToLower(filepath.Base(self)), "bashy") {
		record("calls", "bashy "+strings.Join(args, " "))
		// Like the real bashy, progress goes to stderr; BASHY_STDERR makes the
		// stand-in emit it on success and failure alike.
		if line := os.Getenv("BASHY_STDERR"); line != "" {
			fmt.Fprintln(os.Stderr, line)
		}
		if os.Getenv("BASHY_RESULT") != "" || len(args) != 4 {
			os.Exit(1)
		}
		// BASHY_HANG keeps the installer waiting here, half way through an
		// upgrade, so a test can kill it there.
		if os.Getenv("BASHY_HANG") != "" {
			record("calls", "hanging")
			time.Sleep(time.Hour)
		}
		target := filepath.Join(args[3], "outpost.exe")
		if _, err := os.Stat(target); err == nil {
			fmt.Fprintln(os.Stderr, "failed while checking for a running outpost process")
			os.Exit(1)
		}
		src, err := os.Open(filepath.Join(filepath.Dir(self), "outpost.exe"))
		if err == nil {
			var dst *os.File
			if dst, err = os.Create(target); err == nil {
				_, err = io.Copy(dst, src)
				dst.Close()
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "version":
		fmt.Println(version)
	case "supervisord":
		record("started", version+": supervisord")
		if err := exec.Command(self, "start").Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		time.Sleep(time.Hour)
	case "start":
		record("started", version+": start")
		// OUTPOST_SPAWN runs a command inside this outpost's process tree, the
		// way an outpost SSH session runs one.
		if line := os.Getenv("OUTPOST_SPAWN"); line != "" {
			f := strings.Fields(line)
			c := exec.Command(f[0], f[1:]...)
			c.Env = append(os.Environ(), "OUTPOST_SPAWN=")
			_ = c.Start()
		}
		time.Sleep(time.Hour)
	}
}
