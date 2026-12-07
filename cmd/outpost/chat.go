package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/mesh"
	"github.com/qiangli/outpost/internal/agent/peerplane"
	"github.com/qiangli/outpost/internal/agent/peerticket"
)

func startMeshChat(fc *conf.FileConfig, stateDir string, host *mesh.Host, rdv *mesh.Rendezvous, grants *agent.HostGrants) *mesh.Chat {
	owner := hostGrantOwner(fc)
	if host == nil || rdv == nil || owner == "" || fc.CloudboxTicketPubkey == "" {
		return nil
	}
	source, ok := legacyGrantSource(fc)
	if !ok {
		for _, attachment := range hostGrantSources(fc) {
			if strings.TrimRight(attachment.Endpoint, "/") == strings.TrimRight(fc.PortalURL, "/") {
				source = attachment
				break
			}
		}
	}
	if source.Name == "" {
		return nil
	}
	key, err := peerticket.LoadPubkey(fc.CloudboxTicketPubkey)
	if err != nil {
		slog.Warn("mesh chat: invalid paired ticket key", "err", err)
		return nil
	}
	client := &peerplane.Client{
		BaseURL: cloudboxHTTPBase(fc),
		Token:   fc.AccessToken,
		HC:      &http.Client{Timeout: 10 * time.Second},
	}
	chat, err := mesh.NewChat(host, mesh.ChatConfig{
		Dir: filepath.Join(stateDir, "sphere", "chat"), Owner: owner, TicketKey: key,
		IsMember: func(contact string) bool {
			return grants.ActiveChatMember(source.Name, owner, contact)
		},
		Ticket: client.ChatTicket, MessagesPerHour: fc.ChatMessagesPerHour,
		Sink: stewardChatSink{owner: owner},
	})
	if err != nil {
		slog.Warn("mesh chat: unavailable", "err", err)
		return nil
	}
	rdv.SetChatWake(chat.Wake)
	return chat
}

// requireChatPaired fails with the unpaired message when the local
// outpost has no access token. An explicit --host/--token/--remote or env
// target may name a different (paired) daemon, so the check is skipped then.
func requireChatPaired() error {
	if rootDialOpts.Host != "" || rootDialOpts.Token != "" || rootDialOpts.Remote != "" {
		return nil
	}
	for _, k := range []string{"OUTPOST_HOST", "OUTPOST_ADMIN_ADDR", "OUTPOST_MCP_TOKEN"} {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return nil
		}
	}
	path, err := conf.DefaultConfigPath()
	if err != nil {
		return mesh.ErrUnpairedChat
	}
	fc, err := conf.LoadClientFile(path)
	if err != nil {
		return err
	}
	if fc == nil || strings.TrimSpace(fc.AccessToken) == "" {
		return mesh.ErrUnpairedChat
	}
	return nil
}

func chatCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "chat", Short: "Send and read direct messages over the mesh"}
	var role, requestID string
	var stdin bool
	send := &cobra.Command{
		Use: "send CONTACT TEXT", Short: "Queue a direct message for delivery",
		Args: func(cmd *cobra.Command, args []string) error {
			if stdin {
				return cobra.ExactArgs(1)(cmd, args)
			}
			return cobra.ExactArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireChatPaired(); err != nil {
				return err
			}
			var out mesh.ChatItem
			var text string
			if stdin {
				b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 8193))
				if err != nil {
					return err
				}
				text = string(b)
			} else {
				text = args[1]
			}
			in := map[string]string{"contact": args[0], "text": text, "to": role, "request_id": requestID}
			if err := meshToolRunner(cmd.Context(), "mesh_send", in, &out); err != nil {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", out.ID, out.Status)
			return err
		},
	}
	send.Flags().StringVar(&role, "to", "steward", "recipient role (steward or owner)")

	send.Flags().BoolVar(&stdin, "stdin", false, "read message text from stdin")
	send.Flags().StringVar(&requestID, "request-id", "", "reuse a message ID when retrying a send")

	var since string
	var readJSON bool
	read := &cobra.Command{
		Use: "read CONTACT", Short: "Read locally cached messages",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := requireChatPaired(); err != nil {
				return err
			}
			var out struct {
				Messages []mesh.ChatItem `json:"messages"`
			}
			in := map[string]string{"contact": args[0], "since": since}
			if err := meshToolRunner(cmd.Context(), "mesh_read", in, &out); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if readJSON {
				return json.NewEncoder(w).Encode(out)
			}
			for _, item := range out.Messages {
				if _, err := fmt.Fprintf(w, "%s %s %s %s %q\n", item.TS.Format(time.RFC3339),
					item.ID, item.Status, item.From, item.Text); err != nil {
					return err
				}
			}
			return nil
		},
	}
	read.Flags().StringVar(&since, "since", "", "read messages after this message ID")
	read.Flags().BoolVar(&readJSON, "json", false, "emit JSON")

	var listJSON bool
	list := &cobra.Command{
		Use: "list", Short: "List cached conversations", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := requireChatPaired(); err != nil {
				return err
			}
			var out struct {
				Contacts []string `json:"contacts"`
			}
			if err := meshToolRunner(cmd.Context(), "mesh_list", struct{}{}, &out); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if listJSON {
				return json.NewEncoder(w).Encode(out)
			}
			for _, contact := range out.Contacts {
				if _, err := fmt.Fprintln(w, contact); err != nil {
					return err
				}
			}
			return nil
		},
	}
	list.Flags().BoolVar(&listJSON, "json", false, "emit JSON")
	cmd.AddCommand(send, read, list)
	return cmd
}
