package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/outpost/internal/agent/mesh"
)

func TestChatCmdCallsMeshTools(t *testing.T) {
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
