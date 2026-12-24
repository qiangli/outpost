//go:build unix

// Report inherited descriptors before doing any work for the session.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"

	"golang.org/x/sys/unix"
)

func main() {
	path := "/dev/fd"
	if runtime.GOOS == "linux" {
		path = "/proc/self/fd"
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		panic(err)
	}
	var open []int
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		// Exclude the listing itself (already closed) and runtime-private files.
		if err == unix.EBADF {
			continue
		}
		if err != nil {
			panic(err)
		}
		if flags&unix.FD_CLOEXEC == 0 {
			open = append(open, fd)
		}
	}
	sort.Ints(open)
	fmt.Println(open)
	if os.Args[2] == "pty" {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
	}
}
