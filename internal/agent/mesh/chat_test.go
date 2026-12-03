package mesh

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/qiangli/outpost/internal/agent/peerplane"
)

const (
	chatAlice = "alice@example.test"
	chatBob   = "bob@example.test"
)

type chatSinkFunc func(context.Context, ChatMessage) error

func (f chatSinkFunc) Deliver(ctx context.Context, msg ChatMessage) error {
	return f(ctx, msg)
}

func signedChatTicket(t *testing.T, key ed25519.PrivateKey, profile, subject, pid, id string, expires time.Time) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"iss": "control", "aud": "chat:" + profile, "sub": subject, "peer_id": pid,
		"jti": id, "iat": expires.Add(-10 * time.Minute).Unix(), "exp": expires.Unix(),
	})
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return signed
}

func noChatTicket(context.Context, string) (peerplane.ChatTarget, error) {
	return peerplane.ChatTarget{}, errors.New("offline")
}

func TestChatMembershipStream(t *testing.T) {
	sender, receiver := newTestHost(t), newTestHost(t)
	t.Cleanup(func() { _ = sender.Close(); _ = receiver.Close() })
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var member atomic.Bool
	member.Store(true)
	var deliveries atomic.Int32
	cfg := ChatConfig{
		Dir: t.TempDir(), Owner: chatBob, TicketKey: pub, Ticket: noChatTicket, MessagesPerHour: 1,
		IsMember: func(sub string) bool { return sub == chatAlice && member.Load() },
		Sink: chatSinkFunc(func(context.Context, ChatMessage) error {
			deliveries.Add(1)
			return nil
		}),
	}
	c, err := NewChat(receiver, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sender.h.Connect(ctx, peer.AddrInfo{ID: receiver.h.ID(), Addrs: receiver.h.Addrs()}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	exp := now.Add(10 * time.Minute)
	msg := ChatMessage{
		ID: "2eb073f1-71d0-4e1c-9751-debbbf4ae33c", Seq: 1, From: chatAlice, To: "steward",
		Text: "hello", TS: now,
	}
	talk := func(t *testing.T, ticket string, msg ChatMessage, wantAck bool) {
		t.Helper()
		stream, err := sender.h.NewStream(ctx, receiver.h.ID(), ChatProtocol)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		if err := stream.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(stream)
		if err := enc.Encode(map[string]string{"ticket": ticket}); err != nil {
			t.Fatal(err)
		}
		if err := enc.Encode(msg); err != nil && wantAck {
			t.Fatal(err)
		}
		r := chatScanner(stream)
		if got := r.Scan(); got != wantAck {
			t.Fatalf("got frame %t, want ack %t (read error %v)", got, wantAck, r.Err())
		}
		if wantAck {
			var reply map[string]string
			if err := json.Unmarshal(r.Bytes(), &reply); err != nil || reply["ack"] != msg.ID {
				t.Fatalf("invalid ack: %s (%v)", r.Bytes(), err)
			}
		}
	}
	for _, tt := range []struct {
		name, owner, subject, pid string
		key                       ed25519.PrivateKey
		exp                       time.Time
	}{
		{"wrong audience", chatAlice, chatAlice, sender.PeerID(), key, exp},
		{"wrong peer", chatBob, chatAlice, receiver.PeerID(), key, exp},
		{"expired", chatBob, chatAlice, sender.PeerID(), key, now.Add(-time.Second)},
		{"nonmember", chatBob, "other@example.test", sender.PeerID(), key, exp},
		{"unknown signer", chatBob, chatAlice, sender.PeerID(), otherKey, exp},
	} {
		t.Run(tt.name, func(t *testing.T) {
			talk(t, signedChatTicket(t, tt.key, tt.owner, tt.subject, tt.pid, tt.name, tt.exp), msg, false)
		})
	}
	if got := c.List(); len(got) != 0 {
		t.Fatalf("refused streams created contacts: %v", got)
	}
	ticket := func(id string) string {
		return signedChatTicket(t, key, chatBob, chatAlice, sender.PeerID(), id, exp)
	}
	spoof := msg
	spoof.From = "other@example.test"
	talk(t, ticket("spoof"), spoof, false)
	big := msg
	big.Text = strings.Repeat("a", maxChatText+1)
	talk(t, ticket("big"), big, false)

	fresh := ticket("first")
	talk(t, fresh, msg, true)
	talk(t, fresh, msg, false) // JTI replay
	talk(t, ticket("retry"), msg, true)
	other := msg
	other.ID = "3eb073f1-71d0-4e1c-9751-debbbf4ae33c"
	other.Seq++
	talk(t, ticket("rate"), other, false)

	// Reload the cache and ensure a restart does not reset the contact's
	// rate window or redeliver a previously handled message to the sink.
	reloaded, err := NewChat(receiver, cfg)
	if err != nil {
		t.Fatal(err)
	}
	talk(t, ticket("restart-retry"), msg, true)
	talk(t, ticket("restart-rate"), other, false)
	member.Store(false)
	talk(t, ticket("revoked"), msg, false)
	items, err := reloaded.Read(chatAlice, "")
	if err != nil || len(items) != 1 || items[0].ChatMessage != msg || deliveries.Load() != 1 {
		t.Fatalf("cache = %#v, sink calls = %d, error = %v", items, deliveries.Load(), err)
	}
}

func TestChatOfflineOutboxRecovery(t *testing.T) {
	sender, receiver := newTestHost(t), newTestHost(t)
	t.Cleanup(func() { _ = sender.Close(); _ = receiver.Close() })
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ChatConfig{
		Dir: t.TempDir(), Owner: chatAlice, TicketKey: pub,
		IsMember: func(contact string) bool { return contact == chatBob },
		Ticket:   noChatTicket,
	}
	offline, err := NewChat(sender, cfg)
	if err != nil {
		t.Fatal(err)
	}
	requestID := "11111111-1111-4111-8111-111111111111"
	first, err := offline.SendWithID("BOB@example.test", "one", "", requestID)
	if err != nil || first.Status != chatQueued || first.Seq != 1 {
		t.Fatalf("queue: %+v, %v", first, err)
	}

	// Simulate interruption after a full append and during the next append.
	path := filepath.Join(cfg.Dir, chatFilename(chatAlice, chatBob))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, `{"incomplete":`); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var online atomic.Bool
	var requests atomic.Int32
	attempted := make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg.Ticket = func(_ context.Context, contact string) (peerplane.ChatTarget, error) {
		var target peerplane.ChatTarget
		if !online.Load() {
			select {
			case attempted <- struct{}{}:
			default:
			}
			return target, errors.New("offline")
		}
		id := requests.Add(1)
		target.Ticket = signedChatTicket(t, key, contact, chatAlice, sender.PeerID(),
			time.Unix(int64(id), 0).Format(time.RFC3339), time.Now().Add(10*time.Minute))
		target.Peer.PeerID = receiver.PeerID()
		target.Peer.Addrs = receiver.DialableAddrs()
		return target, nil
	}
	restarted, err := NewChat(sender, cfg)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := restarted.SendWithID(chatBob, "one", "", requestID)
	if err != nil || retry != first {
		t.Fatalf("retry after restart: %+v, %v", retry, err)
	}
	if _, err := restarted.SendWithID(chatBob, "different", "", requestID); err == nil {
		t.Fatal("accepted different content for the same request ID")
	}
	second, err := restarted.Send(chatBob, "two", "owner")
	if err != nil || second.Seq != 2 {
		t.Fatalf("queue after restart: %+v, %v", second, err)
	}
	inbound, err := NewChat(receiver, ChatConfig{
		Dir: t.TempDir(), Owner: chatBob, TicketKey: pub, Ticket: noChatTicket,
		IsMember: func(contact string) bool { return contact == chatAlice },
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); restarted.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-attempted:
	case <-ctx.Done():
		t.Fatal("the outbox did not try delivery")
	}
	pending, err := restarted.Read(chatBob, first.ID)
	if err != nil || !slices.Equal(pending, []ChatItem{second}) {
		t.Fatalf("offline read: %+v, %v", pending, err)
	}

	online.Store(true)
	rdv := &Rendezvous{}
	rdv.SetChatWake(restarted.Wake)
	rdv.wakeChatOutbox()
	for {
		out, err := restarted.Read(chatBob, "")
		if err == nil && len(out) == 2 && out[0].Status == chatDelivered && out[1].Status == chatDelivered {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("outbox did not drain: %+v, %v", out, err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	got, err := inbound.Read(chatAlice, "")
	if err != nil || len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID || got[1].To != "owner" {
		t.Fatalf("receiver cache: %+v, %v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("cache file permissions = %o", info.Mode().Perm())
	}
}
