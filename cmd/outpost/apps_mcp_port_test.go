package main

import (
	"strings"
	"testing"

	"github.com/qiangli/outpost/internal/agent/conf"
)

func TestAppsAddMCPPortPersists(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cmd := appsAddCmd()
	cmd.SetArgs([]string{"fixture", "--url", "https://example.com", "--mcp-port", "18451", "--offline"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	path, err := conf.DefaultConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := conf.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Apps) != 1 || cfg.Apps[0].MCPPort != 18451 {
		t.Fatalf("expected one app with MCPPort 18451, got %+v", cfg.Apps)
	}
}

func TestAppsAddMCPPortRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name, port, scheme, cause, fix string
	}{
		{"out of range", "65536", "http", "not an integer in 0–65535", "retry with --mcp-port N"},
		{"not numeric", "bad", "http", "not an integer in 0–65535", "retry with --mcp-port N"},
		{"wrong scheme", "18451", "tcp", "only supported for http/https apps", "outpost apps add without --mcp-port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			cmd := appsAddCmd()
			cmd.SetArgs([]string{"fixture", "--scheme", tc.scheme, "--port", "8080", "--mcp-port", tc.port, "--offline"})
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.cause) || !strings.Contains(err.Error(), tc.fix) {
				t.Fatalf("expected cause %q and fix %q, got %v", tc.cause, tc.fix, err)
			}
		})
	}
}
