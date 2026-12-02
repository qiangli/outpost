package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/qiangli/outpost/internal/agent"
)

func TestFormatOutpostVersion(t *testing.T) {
	build := agent.BuildInfo{Version: "v1.0.0-rc.37-dev", Commit: "abcdef123456", VCSTime: "2026-11-17T00:00:00Z"}
	const first = "outpost v1.0.0-rc.37-dev (abcdef1, 2026-11-17T00:00:00Z)"
	for _, tc := range []struct{ os, latest, want string }{
		{"linux", "v1.0.0-rc.41", first + "\nlatest: v1.0.0-rc.41, upgrade: " + unixPairInstaller},
		{"windows", "v1.0.0-rc.41", first + "\nlatest: v1.0.0-rc.41, upgrade: " + windowsPairInstaller},
		{"darwin", "v1.0.0-rc.36", first},
		{"linux", "v1.0.0-rc.37", first},
		{"linux", "", first},
	} {
		if got := formatVersion(build, tc.latest, tc.os); got != tc.want {
			t.Errorf("%s latest=%q got %q, want %q", tc.os, tc.latest, got, tc.want)
		}
	}
}

func TestOutpostVersionFlagMatchesSubcommand(t *testing.T) {
	var versions []string
	for _, arg := range []string{"--version", "version"} {
		cmd := newRootCmd("test")
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{arg})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, out.String())
	}
	if !strings.HasPrefix(versions[0], "outpost ") || versions[0] != versions[1] {
		t.Fatalf("version flag and subcommand output = %q", versions)
	}
}
