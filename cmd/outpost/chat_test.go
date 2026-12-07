package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/mesh"
)

func writeChatConfig(t *testing.T, fc *conf.FileConfig) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_CONFIG_HOME", tmp)
	t.Setenv("XDG_CACHE_HOME", tmp)
	for _, k := range []string{"OUTPOST_HOST", "OUTPOST_ADMIN_ADDR", "OUTPOST_MCP_TOKEN"} {
		t.Setenv(k, "")
	}
	old := rootDialOpts
	rootDialOpts.Host, rootDialOpts.Token, rootDialOpts.Remote = "", "", ""
	t.Cleanup(func() { rootDialOpts = old })
	if fc == nil {
		return
	}
	path, err := conf.DefaultConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := conf.SaveFile(path, fc); err != nil {
		t.Fatal(err)
	}
}

func TestChatCmdUnpairedFailsWithPairingCommand(t *testing.T) {
	writeChatConfig(t, nil) // temp home, no token: unpaired
	called := false
	stubMeshToolRunner(t, func(_ context.Context, _ string, _ any, _ any) error {
		called = true
		return nil
	})
	for _, args := range [][]string{
		{"send", "contact@example.test", "hello"},
		{"read", "contact@example.test"},
		{"list"},
	} {
		cmd := chatCmd()
		cmd.SilenceErrors = true
		cmd.SilenceUsage = true
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		if err == nil {
			t.Fatalf("outpost chat %v succeeded, want unpaired error", args)
		}
		for _, want := range []string{"not paired", "outpost register"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("chat %v error = %q, missing %q", args, err, want)
			}
		}
	}
	if called {
		t.Fatal("mesh tool was called while unpaired")
	}
}

func TestChatCmdCallsMeshTools(t *testing.T) {
	writeChatConfig(t, &conf.FileConfig{AccessToken: "test-token"})
	var calls []string
	stubMeshToolRunner(t, func(_ context.Context, name string, _ any, out any) error {
		calls = append(calls, name)
		switch name {
		case "mesh_send":
			meshToolResult(t, out, mesh.ChatItem{ID: "msg-1", Status: "queued"})
		case "mesh_read":
			meshToolResult(t, out, map[string]any{
				"messages": []mesh.ChatItem{{
					ID: "msg-1", Status: "queued", From: "owner@example.test",
					Text: "hello", TS: time.Unix(1700000000, 0).UTC(),
				}},
			})
		case "mesh_list":
			meshToolResult(t, out, map[string]any{"contacts": []string{"contact@example.test"}})
		default:
			t.Fatalf("unexpected MCP tool call %q", name)
		}
		return nil
	})

	for _, args := range [][]string{
		{"send", "contact@example.test", "hello"},
		{"read", "contact@example.test"},
		{"list"},
	} {
		cmd := chatCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("outpost chat %s: %v", strings.Join(args, " "), err)
		}
	}

	if got, want := strings.Join(calls, ","), "mesh_send,mesh_read,mesh_list"; got != want {
		t.Fatalf("tool calls = %q, want %q", got, want)
	}
}
