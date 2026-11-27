//go:build windows

package gui

import (
	"context"

	mq "github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// stubBridge 是 Bridge 端口的测试替身（framework 侧用例不依赖业务桥实现）。
type stubBridge struct {
	id   string
	bus  mq.Bus
	last []string
	sink func(typ, payloadJSON, src string) bool
}

func (s *stubBridge) Start() error           { return nil }
func (s *stubBridge) CloseInstance()         {}
func (s *stubBridge) InstanceID() string     { return s.id }
func (s *stubBridge) SetHWND(uintptr)        {}
func (s *stubBridge) SetLogDir(string)       {}
func (s *stubBridge) SetPrjUsrRoot(string)   {}
func (s *stubBridge) SetProjectOpener(func(string) error) {}
func (s *stubBridge) SetDataOffline(bool)    {}
func (s *stubBridge) SetDevToolsOpener(func()) {}
func (s *stubBridge) SetWindowResizer(func(uintptr)) {}
func (s *stubBridge) SetWindowPlacementSource(func() (int, int, int, int, bool, bool)) {}
func (s *stubBridge) SetInstanceExitSuppressed(bool) {}
func (s *stubBridge) SetNoInstance()         {}
func (s *stubBridge) SetParentInstance(string) {}
func (s *stubBridge) SetSessionID(string)    {}
func (s *stubBridge) EmitFrontend(typ, payloadJSON string) { s.last = append(s.last, typ) }
func (s *stubBridge) PublishEvent(typ, payloadJSON string) (any, []error) {
	s.last = append(s.last, typ)
	return nil, nil
}
func (s *stubBridge) SetEventSink(fn func(typ, payloadJSON, src string) bool) { s.sink = fn }

func (s *stubBridge) WaitForEvent(ctx context.Context, typ string) (map[string]any, error) {
	return nil, context.Canceled
}
func (s *stubBridge) PrjConfigList() map[string]any { return map[string]any{} }
func (s *stubBridge) SessionKind(string) string      { return "" }
func (s *stubBridge) SessionDialogID(string) string  { return "" }
func (s *stubBridge) InboxHasPending(string, string) bool { return false }
func (s *stubBridge) TaskActive(string, string) bool      { return false }
