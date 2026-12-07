package mcpapi

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/mesh"
	"github.com/qiangli/outpost/internal/agent/peerplane"
)

func newTestMeshChat(t *testing.T, contact string) *mesh.Chat {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	host, err := mesh.New(mesh.Config{PrivKey: priv, DisableMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close() })
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	chat, err := mesh.NewChat(host, mesh.ChatConfig{
		Dir: t.TempDir(), Owner: "owner@example.test", TicketKey: pub,
		IsMember: func(value string) bool { return value == contact },
		Ticket: func(context.Context, string) (peerplane.ChatTarget, error) {
			return peerplane.ChatTarget{}, errors.New("offline")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return chat
}

func connectTestChatMCP(t *testing.T, chat *mesh.Chat) *mcp.ClientSession {
	t.Helper()
	const token = "test-bearer"
	configPath := filepath.Join(t.TempDir(), "agent.json")
	if err := conf.SaveFile(configPath, &conf.FileConfig{}); err != nil {
		t.Fatal(err)
	}
	core, err := admincore.New(admincore.Deps{
		ConfigPath: configPath,
		Apps:       agent.NewAppRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	mcpSrv, err := New(Deps{Chat: chat, Core: core, Token: token, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(mcpSrv.Handler())
	t.Cleanup(httpSrv.Close)

	transport := &mcp.StreamableClientTransport{
		Endpoint:   httpSrv.URL,
		HTTPClient: &http.Client{Transport: &bearerRT{token: token, base: http.DefaultTransport}},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "dev"}, nil)
	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func connectUnpairedChatMCP(t *testing.T) *mcp.ClientSession {
	t.Helper()
	const token = "test-bearer"
	configPath := filepath.Join(t.TempDir(), "agent.json")
	if err := conf.SaveFile(configPath, &conf.FileConfig{}); err != nil {
		t.Fatal(err)
	}
	core, err := admincore.New(admincore.Deps{
		ConfigPath: configPath,
		Apps:       agent.NewAppRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	mcpSrv, err := New(Deps{Chat: nil, ChatUnpaired: true, Core: core, Token: token, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(mcpSrv.Handler())
	t.Cleanup(httpSrv.Close)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   httpSrv.URL,
		HTTPClient: &http.Client{Transport: &bearerRT{token: token, base: http.DefaultTransport}},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "dev"}, nil)
	session, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestUnpairedMeshSendToolFailsWithPairingCommand(t *testing.T) {
	session := connectUnpairedChatMCP(t)
	body, isErr := callJSON(t, session, "mesh_send", map[string]any{"contact": "contact@example.test", "text": "hello"})
	if !isErr {
		t.Fatalf("mesh_send succeeded with %q, want unpaired error", body)
	}
	for _, want := range []string{"not paired", "outpost register"} {
		if !strings.Contains(body, want) {
			t.Errorf("mesh_send error = %q, missing %q", body, want)
		}
	}
}

func TestUnpairedDaemonChatFailsWithPairingCommand(t *testing.T) {
	// The daemon API is the MCP endpoint over HTTP; this exercises it
	// through an HTTP client session against a temp-home unpaired server.
	session := connectUnpairedChatMCP(t)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"mesh_send", map[string]any{"contact": "contact@example.test", "text": "hello"}},
		{"mesh_read", map[string]any{"contact": "contact@example.test"}},
		{"mesh_list", map[string]any{}},
		{"chat_send", map[string]any{"contact": "contact@example.test", "text": "hello"}},
	} {
		body, isErr := callJSON(t, session, tc.name, tc.args)
		if !isErr {
			t.Fatalf("%s succeeded with %q, want unpaired error", tc.name, body)
		}
		for _, want := range []string{"not paired", "outpost register"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s error = %q, missing %q", tc.name, body, want)
			}
		}
	}
}

func TestMeshToolsReadAndQueue(t *testing.T) {
	const contact = "contact@example.test"
	chat := newTestMeshChat(t, contact)
	session := connectTestChatMCP(t, chat)
	ctx := t.Context()

	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	descByName := map[string]string{}
	for _, tl := range tools.Tools {
		descByName[tl.Name] = tl.Description
	}
	for _, name := range []string{"mesh_send", "mesh_read", "mesh_list"} {
		desc, ok := descByName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		if !strings.Contains(desc, "outpost mesh direct message, not circle chat") {
			t.Errorf("%s description = %q, want substring %q", name, desc, "outpost mesh direct message, not circle chat")
		}
	}

	call := func(name string, args map[string]any) any {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v (%v)", name, result, err)
		}
		return result.StructuredContent
	}
	sent, ok := call("mesh_send", map[string]any{"contact": contact, "text": "hello"}).(map[string]any)
	id, hasID := sent["id"].(string)
	if !ok || !hasID || id == "" || sent["status"] != "queued" || sent["to"] != "steward" {
		t.Fatalf("send response = %v", sent)
	}
	read, ok := call("mesh_read", map[string]any{"contact": contact}).(map[string]any)
	if !ok {
		t.Fatalf("read response = %v", read)
	}
	messages, ok := read["messages"].([]any)
	if !ok || len(messages) != 1 {
		t.Fatalf("read response = %v", read)
	}
	message, ok := messages[0].(map[string]any)
	if !ok || message["id"] != id {
		t.Fatalf("cached message = %v", messages[0])
	}
	list, ok := call("mesh_list", map[string]any{}).(map[string]any)
	if !ok {
		t.Fatalf("list response = %v", list)
	}
	contacts, ok := list["contacts"].([]any)
	if !ok || len(contacts) != 1 || contacts[0] != contact {
		t.Fatalf("list response = %v", list)
	}
}

func TestChatToolsAreRefusingAliases(t *testing.T) {
	const contact = "contact@example.test"
	chat := newTestMeshChat(t, contact)

	for _, tc := range []struct {
		name string
		chat *mesh.Chat
	}{
		{name: "with_mesh_chat", chat: chat},
		{name: "without_mesh_chat", chat: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connectTestChatMCP(t, tc.chat)
			cases := []struct {
				alias    string
				meshTool string
				args     map[string]any
			}{
				{
					alias:    "chat_send",
					meshTool: "mesh_send",
					args:     map[string]any{"contact": contact, "text": "do not queue"},
				},
				{
					alias:    "chat_send",
					meshTool: "mesh_send",
					args:     map[string]any{"message": "circle-chat-shaped-payload"},
				},
				{
					alias:    "chat_read",
					meshTool: "mesh_read",
					args:     map[string]any{"contact": contact},
				},
				{
					alias:    "chat_read",
					meshTool: "mesh_read",
					args:     map[string]any{"limit": 10},
				},
				{
					alias:    "chat_list",
					meshTool: "mesh_list",
					args:     map[string]any{},
				},
			}
			for _, c := range cases {
				body, isErr := callJSON(t, session, c.alias, c.args)
				if !isErr {
					t.Fatalf("%s(%v) succeeded with %q, want refusal error", c.alias, c.args, body)
				}
				for _, want := range []string{
					"now belong to bashy circle chat",
					"call " + c.meshTool,
					"mesh direct message",
					"bashy's " + c.alias + " for circle chat",
				} {
					if !strings.Contains(body, want) {
						t.Errorf("%s(%v) error = %q, missing %q", c.alias, c.args, body, want)
					}
				}
			}
		})
	}
	if got := chat.List(); len(got) != 0 {
		t.Fatalf("refused chat_send still mutated mesh chat cache: %v", got)
	}
}
