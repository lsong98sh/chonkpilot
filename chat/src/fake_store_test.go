package chat

import (
	"context"
)

// fakeTurnStore 是 TurnStore 的记录型内存桩（测试专用）。
type fakeTurnStore struct {
	messages  []Message
	events    []TurnEvent
	inbox     []string
	pending   []pendingSave
	committed map[string]bool
	failWith  error
}

type pendingSave struct {
	call    ToolCall
	content string
}

func (s *fakeTurnStore) SaveMessage(_ context.Context, msg Message) error {
	if s.failWith != nil {
		return s.failWith
	}
	s.messages = append(s.messages, msg)
	return nil
}

func (s *fakeTurnStore) CommitInbox(_ context.Context, inboxID string, msg Message) error {
	if s.failWith != nil {
		return s.failWith
	}
	if s.committed == nil {
		s.committed = map[string]bool{}
	}
	if s.committed[inboxID] {
		return nil
	}
	s.committed[inboxID] = true
	s.inbox = append(s.inbox, inboxID)
	s.messages = append(s.messages, msg)
	return nil
}

func (s *fakeTurnStore) SavePendingTool(_ context.Context, call ToolCall, content string) error {
	if s.failWith != nil {
		return s.failWith
	}
	s.pending = append(s.pending, pendingSave{call: call, content: content})
	return nil
}

func (s *fakeTurnStore) AppendEvent(_ context.Context, ev TurnEvent) error {
	if s.failWith != nil {
		return s.failWith
	}
	s.events = append(s.events, ev)
	return nil
}