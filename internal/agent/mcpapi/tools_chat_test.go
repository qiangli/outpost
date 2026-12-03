package mcpapi

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"testing"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/outpost/internal/agent/mesh"
	"github.com/qiangli/outpost/internal/agent/peerplane"
)

func TestChatToolsReadAndQueue(t *testing.T) {
	priv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	host, err := mesh.New(mesh.Config{PrivKey: priv, DisableMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	const contact = "contact@example.test"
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
	const token = "test-bearer"
	httpSrv, server := newTestMCP(t, token)
	server.registerChatTools(chat)
	ctx := t.Context()
	transport := &mcp.StreamableClientTransport{
		Endpoint:   httpSrv.URL,
		HTTPClient: &http.Client{Transport: &bearerRT{token: token, base: http.DefaultTransport}},
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "dev"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, args map[string]any) any {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v (%v)", name, result, err)
		}
		return result.StructuredContent
	}
	sent, ok := call("chat_send", map[string]any{"contact": contact, "text": "hello"}).(map[string]any)
	id, hasID := sent["id"].(string)
	if !ok || !hasID || id == "" || sent["status"] != "queued" || sent["to"] != "steward" {
		t.Fatalf("send response = %v", sent)
	}
	read, ok := call("chat_read", map[string]any{"contact": contact}).(map[string]any)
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
	list, ok := call("chat_list", map[string]any{}).(map[string]any)
	if !ok {
		t.Fatalf("list response = %v", list)
	}
	contacts, ok := list["contacts"].([]any)
	if !ok || len(contacts) != 1 || contacts[0] != contact {
		t.Fatalf("list response = %v", list)
	}
}
