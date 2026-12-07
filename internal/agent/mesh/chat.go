package mesh

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"

	"github.com/qiangli/outpost/internal/agent/peerplane"
	"github.com/qiangli/outpost/internal/agent/peerticket"
)

// UnpairedChatMessage is the single failure for a direct chat attempt on
// an outpost that is not paired. It names the cause and the pairing command.
const UnpairedChatMessage = "this outpost is not paired: direct chat requires pairing — run `outpost register` to pair this outpost"

// ErrUnpairedChat is returned by every direct chat send path when unpaired.
var ErrUnpairedChat = errors.New(UnpairedChatMessage)

const (
	ChatProtocol  protocol.ID = "/dhnt/chat/1"
	maxChatText               = 8 << 10
	maxChatFrame              = 6*maxChatText + 4096 // JSON escaping and frame metadata
	maxChatFrames             = 64                   // including authentication
	chatTimeout               = 20 * time.Second
)

type ChatMessage struct {
	ID   string    `json:"id"`
	Seq  uint64    `json:"seq"`
	From string    `json:"from"`
	To   string    `json:"to"`
	Text string    `json:"text"`
	TS   time.Time `json:"ts"`
}

// InboundSink receives cache-backed inbound messages. If delivery fails,
// the peer retries the same ID. Implementations with side effects should
// make delivery idempotent by message ID.
type InboundSink interface {
	Deliver(context.Context, ChatMessage) error
}

type ChatConfig struct {
	Dir             string
	Owner           string
	TicketKey       ed25519.PublicKey
	IsMember        func(string) bool
	Ticket          func(context.Context, string) (peerplane.ChatTarget, error)
	MessagesPerHour int
	Sink            InboundSink
}

type Chat struct {
	host     *Host
	cfg      ChatConfig
	verifier *peerticket.Verifier
	wake     chan struct{}

	mu       sync.Mutex
	logs     map[string]*chatLog
	inflight map[string]map[string]bool // sink deliveries, keyed by contact and message ID
}

func NewChat(host *Host, cfg ChatConfig) (*Chat, error) {
	cfg.Owner = normalizeContact(cfg.Owner)
	if host == nil || cfg.Dir == "" || !validContact(cfg.Owner) ||
		len(cfg.TicketKey) != ed25519.PublicKeySize || cfg.IsMember == nil || cfg.Ticket == nil {
		return nil, errors.New("chat requires a paired mesh host, a ticket key and a member list")
	}
	if cfg.MessagesPerHour <= 0 {
		cfg.MessagesPerHour = 30
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	c := &Chat{
		host: host, cfg: cfg, verifier: peerticket.NewVerifier(0),
		wake: make(chan struct{}, 1), logs: make(map[string]*chatLog),
		inflight: make(map[string]map[string]bool),
	}
	if err := c.loadLogs(); err != nil {
		return nil, err
	}
	host.h.SetStreamHandler(ChatProtocol, c.handleStream)
	return c, nil
}

func normalizeContact(contact string) string {
	contact = strings.TrimSpace(contact)
	if strings.Contains(contact, "@") {
		return strings.ToLower(contact)
	}
	return contact
}

func validContact(contact string) bool {
	return contact != "" && len(contact) <= 320 && utf8.ValidString(contact) &&
		!strings.ContainsFunc(contact, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) })
}

func validChatID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if r != '-' {
				return false
			}
		} else if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func validChatText(text string) bool {
	return len(text) <= maxChatText && utf8.ValidString(text) && strings.TrimSpace(text) != ""
}

func (c *Chat) Send(contact, text, to string) (ChatItem, error) {
	return c.SendWithID(contact, text, to, "")
}

// SendWithID preserves the original outbox item when a local caller retries.
func (c *Chat) SendWithID(contact, text, to, requestID string) (ChatItem, error) {
	contact = normalizeContact(contact)
	if !validContact(contact) || contact == c.cfg.Owner {
		return ChatItem{}, errors.New("provide a contact email or profile ID other than your own")
	}
	if to == "" {
		to = "steward"
	}
	if to != "steward" && to != "owner" {
		return ChatItem{}, errors.New("chat recipient role must be steward or owner")
	}
	if !validChatText(text) {
		return ChatItem{}, errors.New("message must contain 1 to 8192 bytes of UTF-8 text")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	log := c.logFor(contact)
	if requestID == "" {
		var id [16]byte
		rand.Read(id[:])
		id[6] = id[6]&0x0f | 0x40
		id[8] = id[8]&0x3f | 0x80
		requestID = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	} else if !validChatID(requestID) {
		return ChatItem{}, errors.New("invalid chat request ID")
	}
	if i, ok := log.byID[requestID]; ok {
		item := log.items[i]
		if item.From != c.cfg.Owner || item.Text != text || item.To != to {
			return ChatItem{}, errors.New("chat request ID conflict")
		}
		return item, nil
	}
	now := time.Now().UTC()
	msg := ChatMessage{
		ID:  requestID,
		Seq: log.seq + 1, From: c.cfg.Owner, To: to, Text: text, TS: now,
	}
	if err := c.appendEvent(chatEvent{Contact: contact, ID: msg.ID, Status: chatQueued, Message: &msg, At: now}); err != nil {
		return ChatItem{}, err
	}
	c.Wake()
	return ChatItem{ChatMessage: msg, Status: chatQueued}, nil
}

func (c *Chat) Read(contact, since string) ([]ChatItem, error) {
	contact = normalizeContact(contact)
	if !validContact(contact) {
		return nil, errors.New("provide a contact email or profile ID")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.logs[contact]
	start := 0
	if since != "" {
		if l == nil {
			return nil, errors.New("unknown chat cursor")
		}
		i, ok := l.byID[since]
		if !ok {
			return nil, errors.New("unknown chat cursor")
		}
		start = i + 1
	}
	items := []ChatItem{}
	if l != nil {
		items = append(items, l.items[start:]...)
	}
	return items, nil
}

func (c *Chat) List() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	contacts := []string{}
	for contact, l := range c.logs {
		if len(l.items) > 0 {
			contacts = append(contacts, contact)
		}
	}
	slices.Sort(contacts)
	return contacts
}

func (c *Chat) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run attempts queued deliveries at startup, on send and when rendezvous
// reports activity. One worker preserves sequence order within a contact.
func (c *Chat) Run(ctx context.Context) {
	defer c.host.h.RemoveStreamHandler(ChatProtocol)
	c.Wake()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			for _, contact := range c.List() {
				if ctx.Err() != nil {
					return
				}
				c.drainContact(ctx, contact)
			}
		}
	}
}

func (c *Chat) drainContact(ctx context.Context, contact string) {
	c.mu.Lock()
	l := c.logs[contact]
	n := min(len(l.pending), maxChatFrames-1)
	pending := make([]ChatItem, n)
	for i, index := range l.pending[:n] {
		pending[i] = l.items[index]
	}
	c.mu.Unlock()
	if len(pending) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	if err := c.sendBatch(ctx, contact, pending); err != nil {
		// Keep the queue intact. The rendezvous sweep retries with a fresh ticket.
		c.host.log.Debug("mesh chat: delivery deferred")
		return
	}
	if len(pending) == maxChatFrames-1 {
		c.Wake()
	}
}

func (c *Chat) sendBatch(ctx context.Context, contact string, pending []ChatItem) error {
	target, err := c.cfg.Ticket(ctx, contact)
	if err != nil {
		return err
	}
	pid, err := peer.Decode(target.Peer.PeerID)
	if err != nil {
		return err
	}
	if target.Ticket == "" || len(target.Ticket) > maxChatFrame-100 || pid == c.host.h.ID() {
		return errors.New("invalid chat ticket target")
	}
	ctx = network.WithAllowLimitedConn(ctx, "mesh chat")
	info := peer.AddrInfo{ID: pid}
	for _, addr := range parseMultiaddrs(target.Peer.Addrs) {
		transport, addressedPeer := peer.SplitAddr(addr)
		if transport != nil && (addressedPeer == "" || addressedPeer == pid) {
			info.Addrs = append(info.Addrs, transport)
		}
	}
	if err := c.host.h.Connect(ctx, info); err != nil {
		return err
	}
	stream, err := c.host.h.NewStream(ctx, pid, ChatProtocol)
	if err != nil {
		return err
	}
	defer stream.Reset()
	deadline, _ := ctx.Deadline()
	if err := stream.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = stream.Reset() })
	defer stop()
	enc := json.NewEncoder(stream)
	if err := enc.Encode(struct {
		Ticket string `json:"ticket"`
	}{target.Ticket}); err != nil {
		return err
	}
	r := chatScanner(stream)
	for _, item := range pending {
		if err := enc.Encode(item.ChatMessage); err != nil {
			return err
		}
		var reply struct {
			Ack string `json:"ack"`
		}
		if !r.Scan() || json.Unmarshal(r.Bytes(), &reply) != nil || reply.Ack != item.ID {
			return errors.New("chat ack missing or invalid")
		}
		c.mu.Lock()
		err := c.appendEvent(chatEvent{Contact: contact, ID: item.ID, Status: chatDelivered, At: time.Now().UTC()})
		c.mu.Unlock()
		if err != nil {
			return err
		}
	}
	return stream.Close()
}

func chatScanner(stream network.Stream) *bufio.Scanner {
	r := bufio.NewScanner(stream)
	r.Buffer(make([]byte, 4096), maxChatFrame)
	return r
}

func (c *Chat) handleStream(stream network.Stream) {
	if err := c.receiveStream(stream); err != nil {
		// Only fixed reasons are logged. Tickets, identities and text stay private.
		c.host.log.Debug("mesh chat: stream refused", slog.Any("reason", err))
		_ = stream.Reset()
		return
	}
	_ = stream.Close()
}

func (c *Chat) receiveStream(stream network.Stream) error {
	ctx, cancel := context.WithTimeout(context.Background(), chatTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := stream.SetDeadline(deadline); err != nil {
		return errors.New("cannot set chat stream deadline")
	}
	r := chatScanner(stream)
	var hello struct {
		Ticket string `json:"ticket"`
	}
	if !r.Scan() || json.Unmarshal(r.Bytes(), &hello) != nil || hello.Ticket == "" {
		return errors.New("missing chat ticket")
	}
	claims, err := c.verifier.VerifyChat(hello.Ticket, c.cfg.TicketKey, c.cfg.Owner,
		stream.Conn().RemotePeer().String(), func(sub string) bool {
			contact := normalizeContact(sub)
			return validContact(contact) && c.cfg.IsMember(contact)
		})
	if err != nil {
		// A parser error may embed claim text supplied by the remote peer.
		if errors.Is(err, peerticket.ErrMalformed) {
			return peerticket.ErrMalformed
		}
		return err
	}
	contact := normalizeContact(claims.Subject)
	enc := json.NewEncoder(stream)
	for i := 1; r.Scan(); i++ {
		if i >= maxChatFrames {
			return errors.New("chat frame limit reached")
		}
		if !time.Now().Before(claims.ExpiresAt) || !c.cfg.IsMember(contact) {
			return errors.New("chat membership expired or revoked")
		}
		var msg ChatMessage
		if json.Unmarshal(r.Bytes(), &msg) != nil || !validChatID(msg.ID) ||
			msg.Seq == 0 || normalizeContact(msg.From) != contact || msg.TS.IsZero() ||
			(msg.To != "steward" && msg.To != "owner") || !validChatText(msg.Text) {
			return errors.New("invalid chat message")
		}
		msg.From = contact
		if err := c.receiveMessage(ctx, contact, msg); err != nil {
			return err
		}
		if err := enc.Encode(struct {
			Ack string `json:"ack"`
		}{msg.ID}); err != nil {
			return errors.New("chat ack write failed")
		}
	}
	if r.Err() != nil {
		return errors.New("chat frame read failed")
	}
	return nil
}

func (c *Chat) receiveMessage(ctx context.Context, contact string, msg ChatMessage) error {
	c.mu.Lock()
	l := c.logFor(contact)
	now := time.Now().UTC()
	if i, ok := l.byID[msg.ID]; ok {
		item := l.items[i]
		if item.Status != chatReceived || item.Seq != msg.Seq || item.To != msg.To ||
			item.Text != msg.Text || !item.TS.Equal(msg.TS) {
			c.mu.Unlock()
			return errors.New("chat message ID conflict")
		}
		if !l.unhandled[msg.ID] {
			c.mu.Unlock()
			return nil
		}
	} else {
		l.pruneRate(now)
		if len(l.received) >= c.cfg.MessagesPerHour {
			c.mu.Unlock()
			return errors.New("chat contact rate limit reached")
		}
		if err := c.appendEvent(chatEvent{Contact: contact, ID: msg.ID, Status: chatReceived, Message: &msg, At: now}); err != nil {
			c.mu.Unlock()
			return errors.New("chat cache append failed")
		}
	}

	active := c.inflight[contact]
	if active == nil {
		active = make(map[string]bool)
		c.inflight[contact] = active
	}
	if active[msg.ID] {
		c.mu.Unlock()
		return errors.New("chat message delivery is in progress")
	}
	active[msg.ID] = true
	c.mu.Unlock()

	var err error
	if c.cfg.Sink == nil {
		c.host.log.Debug("mesh chat: inbound message cached")
	} else {
		err = c.cfg.Sink.Deliver(ctx, msg)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	delete(active, msg.ID)
	if len(active) == 0 {
		delete(c.inflight, contact)
	}
	if err != nil {
		return errors.New("chat inbound delivery deferred")
	}
	if err := c.appendEvent(chatEvent{Contact: contact, ID: msg.ID, Status: chatHandled, At: now}); err != nil {
		return errors.New("chat receipt append failed")
	}
	return nil
}
