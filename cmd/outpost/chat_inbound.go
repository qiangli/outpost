package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/qiangli/outpost/internal/agent/mesh"
	"github.com/qiangli/outpost/internal/bashypath"
	"github.com/qiangli/yoke/pkg/binmgr"
)

type stewardChatSink struct {
	owner string
}

func (s stewardChatSink) Deliver(ctx context.Context, msg mesh.ChatMessage) error {
	bin, _, err := bashypath.Find(nil)
	if err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		mesh.ChatMessage
		Owner string `json:"owner"`
	}{msg, s.owner})
	if err != nil {
		return err
	}
	child := binmgr.Command(ctx, bin, "steward", "inbound")
	child.Stdin = bytes.NewReader(body)
	if err := child.Run(); err != nil {
		return fmt.Errorf("steward inbound: %w", err)
	}
	return nil
}
