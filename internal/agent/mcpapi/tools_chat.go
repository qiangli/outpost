package mcpapi

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/outpost/internal/agent/mesh"
)

type chatSendIn struct {
	Contact   string `json:"contact" jsonschema:"Contact email or profile ID"`
	Text      string `json:"text" jsonschema:"Message text"`
	RequestID string `json:"request_id,omitempty" jsonschema:"Reuse this message ID when retrying a send"`
	To        string `json:"to,omitempty" jsonschema:"Recipient role (steward or owner; defaults to steward)"`
}

type chatReadIn struct {
	Contact string `json:"contact" jsonschema:"Contact email or profile ID used in the local cache"`
	Since   string `json:"since,omitempty" jsonschema:"Return messages after this message ID"`
}

type chatReadOut struct {
	Messages []mesh.ChatItem `json:"messages"`
}

type chatListOut struct {
	Contacts []string `json:"contacts"`
}

func (s *Server) registerChatTools(chat *mesh.Chat) {
	mcp.AddTool(s.mcp, &mcp.Tool{Name: "chat_send", Description: "Queue a direct message for delivery when the contact is reachable."},
		func(_ context.Context, _ *mcp.CallToolRequest, in chatSendIn) (*mcp.CallToolResult, mesh.ChatItem, error) {
			item, err := chat.SendWithID(in.Contact, in.Text, in.To, in.RequestID)
			return nil, item, err
		})
	mcp.AddTool(s.mcp, &mcp.Tool{Name: "chat_read", Description: "Read a direct message conversation from the local offline cache."},
		func(_ context.Context, _ *mcp.CallToolRequest, in chatReadIn) (*mcp.CallToolResult, chatReadOut, error) {
			items, err := chat.Read(in.Contact, in.Since)
			return nil, chatReadOut{Messages: items}, err
		})
	mcp.AddTool(s.mcp, &mcp.Tool{Name: "chat_list", Description: "List locally cached direct message conversations."},
		func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, chatListOut, error) {
			return nil, chatListOut{Contacts: chat.List()}, nil
		})
}
