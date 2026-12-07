package mcpapi

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/outpost/internal/agent/mesh"
)

type meshSendIn struct {
	Contact   string `json:"contact" jsonschema:"Contact email or profile ID"`
	Text      string `json:"text" jsonschema:"Message text"`
	RequestID string `json:"request_id,omitempty" jsonschema:"Reuse this message ID when retrying a send"`
	To        string `json:"to,omitempty" jsonschema:"Recipient role (steward or owner; defaults to steward)"`
}

type meshReadIn struct {
	Contact string `json:"contact" jsonschema:"Contact email or profile ID used in the local cache"`
	Since   string `json:"since,omitempty" jsonschema:"Return messages after this message ID"`
}

type meshReadOut struct {
	Messages []mesh.ChatItem `json:"messages"`
}

type meshListOut struct {
	Contacts []string `json:"contacts"`
}

func refusedChatAliasError(alias, meshCall string) error {
	return fmt.Errorf(
		"outpost MCP refuses %s because chat_send, chat_read, and chat_list now belong to bashy circle chat; call %s for an outpost mesh direct message, or call bashy's %s for circle chat",
		alias, meshCall, alias,
	)
}

func (s *Server) registerChatAliases() {
	for _, a := range []struct {
		alias    string
		meshTool string
		meshCall string
	}{
		{
			alias:    "chat_send",
			meshTool: "mesh_send",
			meshCall: `mesh_send({"contact":"<contact>","text":"<text>"})`,
		},
		{
			alias:    "chat_read",
			meshTool: "mesh_read",
			meshCall: `mesh_read({"contact":"<contact>"})`,
		},
		{
			alias:    "chat_list",
			meshTool: "mesh_list",
			meshCall: `mesh_list({})`,
		},
	} {
		alias, meshTool, meshCall := a.alias, a.meshTool, a.meshCall
		mcp.AddTool(s.mcp, &mcp.Tool{
			Name: alias,
			Description: fmt.Sprintf(
				"Refusing alias on outpost MCP (%s now belongs to bashy circle chat); call %s for an outpost mesh direct message, or bashy's %s for circle chat.",
				alias, meshTool, alias,
			),
		}, func(_ context.Context, _ *mcp.CallToolRequest, _ map[string]any) (*mcp.CallToolResult, any, error) {
			if s.chatUnpaired {
				return nil, nil, mesh.ErrUnpairedChat
			}
			return nil, nil, refusedChatAliasError(alias, meshCall)
		})
	}
}

// registerUnpairedChatTools registers mesh_send/read/list as stubs that
// always fail with the unpaired message, so a daemon API or MCP caller on
// an unpaired outpost gets the cause and fix instead of an unknown tool.
func (s *Server) registerUnpairedChatTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_send",
		Description: "Queue a direct message for delivery when the contact is reachable (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ meshSendIn) (*mcp.CallToolResult, mesh.ChatItem, error) {
		return nil, mesh.ChatItem{}, mesh.ErrUnpairedChat
	})
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_read",
		Description: "Read a direct message conversation from the local offline cache (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ meshReadIn) (*mcp.CallToolResult, meshReadOut, error) {
		return nil, meshReadOut{}, mesh.ErrUnpairedChat
	})
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_list",
		Description: "List locally cached direct message conversations (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, meshListOut, error) {
		return nil, meshListOut{}, mesh.ErrUnpairedChat
	})
}

func (s *Server) registerChatTools(chat *mesh.Chat) {
	s.registerChatAliases()
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_send",
		Description: "Queue a direct message for delivery when the contact is reachable (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in meshSendIn) (*mcp.CallToolResult, mesh.ChatItem, error) {
		item, err := chat.SendWithID(in.Contact, in.Text, in.To, in.RequestID)
		return nil, item, err
	})
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_read",
		Description: "Read a direct message conversation from the local offline cache (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in meshReadIn) (*mcp.CallToolResult, meshReadOut, error) {
		items, err := chat.Read(in.Contact, in.Since)
		return nil, meshReadOut{Messages: items}, err
	})
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "mesh_list",
		Description: "List locally cached direct message conversations (outpost mesh direct message, not circle chat).",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, meshListOut, error) {
		return nil, meshListOut{Contacts: chat.List()}, nil
	})
}
