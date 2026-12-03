package mesh

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	chatQueued    = "queued"
	chatDelivered = "delivered"
	chatReceived  = "received"
	chatHandled   = "handled"
)

// ChatItem is a message in the local offline cache with its delivery status.
type ChatItem struct {
	ChatMessage
	Status string `json:"status"`
}

// chatEvent records either a message or a transition for an existing ID.
// The same journal backs the cache and outbox, so enqueue is one durable write.
type chatEvent struct {
	Owner   string       `json:"owner"`
	Contact string       `json:"contact"`
	ID      string       `json:"id"`
	Status  string       `json:"status"`
	Message *ChatMessage `json:"message,omitempty"`
	At      time.Time    `json:"at"`
}

type chatLog struct {
	items     []ChatItem
	byID      map[string]int
	pending   []int
	seq       uint64
	received  []time.Time
	unhandled map[string]bool
}

func (l *chatLog) apply(e chatEvent) error {
	i, exists := l.byID[e.ID]
	switch e.Status {
	case chatQueued, chatReceived:
		if exists || e.Message == nil || e.Message.ID != e.ID {
			return errors.New("invalid chat journal message")
		}
		l.byID[e.ID] = len(l.items)
		l.items = append(l.items, ChatItem{ChatMessage: *e.Message, Status: e.Status})
		if e.Status == chatQueued {
			l.seq = max(l.seq, e.Message.Seq)
			l.pending = append(l.pending, len(l.items)-1)
		} else {
			l.unhandled[e.ID] = true
			l.pruneRate(e.At)
			l.received = append(l.received, e.At)
		}
	case chatDelivered:
		if !exists || len(l.pending) == 0 || l.pending[0] != i {
			return errors.New("invalid chat journal acknowledgement")
		}
		l.items[i].Status = chatDelivered
		l.pending = l.pending[1:]
	case chatHandled:
		if !exists || l.items[i].Status != chatReceived {
			return errors.New("invalid chat journal receipt")
		}
		delete(l.unhandled, e.ID)
	default:
		return errors.New("invalid chat journal status")
	}
	return nil
}

func (l *chatLog) pruneRate(now time.Time) {
	cutoff := now.Add(-time.Hour)
	for len(l.received) > 0 && !l.received[0].After(cutoff) {
		l.received = l.received[1:]
	}
}

func (c *Chat) logFor(contact string) *chatLog {
	l := c.logs[contact]
	if l == nil {
		l = &chatLog{byID: make(map[string]int), unhandled: make(map[string]bool)}
		c.logs[contact] = l
	}
	return l
}

func chatFilename(owner, contact string) string {
	return fmt.Sprintf("%x.jsonl", sha256.Sum256([]byte(owner+"\x00"+contact)))
}

func (c *Chat) loadLogs() error {
	entries, err := os.ReadDir(c.cfg.Dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type().IsRegular() && filepath.Ext(e.Name()) == ".jsonl" {
			if err := c.loadLog(e.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Chat) loadLog(name string) error {
	f, err := os.OpenFile(filepath.Join(c.cfg.Dir, name), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, maxChatFrame+4096)
	var offset int64
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				// A crash may leave the last write unfinished.
				return f.Truncate(offset)
			}
			return nil
		}
		if err != nil {
			return err
		}
		var record chatEvent
		if err := json.Unmarshal(line, &record); err != nil {
			return errors.New("invalid chat journal JSON")
		}
		if chatFilename(record.Owner, record.Contact) != name {
			return errors.New("invalid chat journal contact")
		}
		if record.Owner != c.cfg.Owner {
			return nil
		}
		if err := c.logFor(record.Contact).apply(record); err != nil {
			return err
		}
		offset += int64(len(line))
	}
}

// appendEvent runs with c.mu held. Send and receive commit their state to
// disk before the caller sees an enqueue result or the peer receives an ack.
func (c *Chat) appendEvent(e chatEvent) error {
	e.Owner = c.cfg.Owner
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(c.cfg.Dir, chatFilename(e.Owner, e.Contact)),
		os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	offset, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return errors.Join(err, f.Truncate(offset))
	}
	if err := f.Sync(); err != nil {
		return errors.Join(err, f.Truncate(offset))
	}
	return c.logFor(e.Contact).apply(e)
}
