package peerplane

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChatTicketRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/peer/chat-ticket" ||
			r.Header.Get("Authorization") != "Bearer paired-host" {
			t.Error("unexpected ticket request method, path or credential")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			len(body) != 1 || body["to"] != "member@example.test" {
			t.Errorf("ticket request body = %v (%v)", body, err)
		}
		_, _ = w.Write([]byte(`{"ticket":"signed","peer":{"peer_id":"peer","addrs":["/dns/example.test"]}}`))
	}))
	defer srv.Close()
	client := Client{BaseURL: srv.URL, Token: "paired-host"}
	resp, err := client.ChatTicket(context.Background(), "member@example.test")
	if err != nil || resp.Ticket != "signed" || resp.Peer.PeerID != "peer" || len(resp.Peer.Addrs) != 1 {
		t.Fatalf("ticket response = %+v (%v)", resp, err)
	}
}
