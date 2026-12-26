package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadExecStdinForwardsPipeAndFile(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	want := "line one\x00\nline two\n"
	go func() { io.WriteString(w, want); w.Close() }()
	got, err := readExecStdin(r, io.Discard, 1<<10, time.Minute)
	if err != nil || string(got) != want {
		t.Fatalf("pipe: got %q, %v", got, err)
	}

	p := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(p, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err = readExecStdin(f, io.Discard, 1<<10, time.Minute); err != nil || string(got) != want {
		t.Fatalf("file: got %q, %v", got, err)
	}
}

func TestReadExecStdinIgnoresDevNullAndClosedInput(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := readExecStdin(f, io.Discard, 1<<10, time.Minute); err != nil || got != nil {
		t.Fatalf("null device: got %q, %v", got, err)
	}
	f.Close()
	if got, err := readExecStdin(f, io.Discard, 1<<10, time.Minute); err != nil || got != nil {
		t.Fatalf("closed: got %q, %v", got, err)
	}
}

func TestReadExecStdinRefusesTooMuch(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	go func() { w.Write(bytes.Repeat([]byte("x"), 11)); w.Close() }()
	got, err := readExecStdin(r, io.Discard, 10, time.Minute)
	if got != nil || err == nil || !strings.Contains(err.Error(), "sftp put") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestReadExecStdinSaysWhatItWaitsFor(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	nr, nw := io.Pipe()
	go func() {
		// The input ends only once the notice was seen.
		buf := make([]byte, 256)
		n, _ := nr.Read(buf)
		w.WriteString(string(buf[:n]))
		w.Close()
	}()
	got, err := readExecStdin(r, nw, 1<<10, time.Millisecond)
	if err != nil || !strings.Contains(string(got), "pass -n") {
		t.Fatalf("got %q, %v", got, err)
	}
}
