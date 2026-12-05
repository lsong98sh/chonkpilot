package flowtest

import (
	"time"

	"github.com/lsong98sh/chonkpilot-agent/flow"
)

// Subflow 把子 Flow 当作一个 Action 执行：输入是父激活的 Input，输出是子 Flow
// Complete 的 Output；子 Flow 挂起时，父激活 Park 在同一个 wait key 上，信号
// 到达后继续驱动子 Flow。用于验证"工具 = 子流程"的语义（原型：子引擎在内存）。
type Subflow struct {
	Def      *flow.Definition
	Handlers map[string]flow.Handler
	Now      time.Time

	Child *flow.Engine
}

func (s *Subflow) Execute(ctx *flow.ExecCtx) (flow.Outcome, error) {
	if s.Child == nil && ctx.Checkpoint != nil {
		if raw, ok := checkpointBytes(ctx.Checkpoint); ok {
			if snap, err := flow.DecodeSnapshot(raw); err == nil {
				if child, err := flow.Restore(s.Def, s.Handlers, s.Now, snap); err == nil {
					s.Child = child
				}
			}
		}
	}
	if s.Child == nil {
		child, err := flow.New(s.Def, s.Handlers, s.Now)
		if err != nil {
			return Fail("subflow: "+err.Error(), false, flow.EffectNone)
		}
		if err := child.Start(ctx.Act.Input); err != nil {
			return Fail("subflow start: "+err.Error(), false, flow.EffectNone)
		}
		s.Child = child
	}
	if ctx.HasWake {
		if err := s.Child.Deliver(flow.Signal{Key: s.childWaitKey(), Payload: ctx.Wake}); err != nil {
			return Fail("subflow deliver: "+err.Error(), false, flow.EffectNone)
		}
	}
	s.Child.Run()
	if s.Child.Inst.Done {
		if s.Child.Inst.Final != flow.ActCompleted {
			return Fail("subflow failed: "+string(s.Child.Inst.Final), false, flow.EffectApplied)
		}
		return OK(childOutput(s.Child)), nil
	}
	key := s.childWaitKey()
	if key == "" {
		return Fail("subflow idle without wait", false, flow.EffectUnknown)
	}
	raw, err := flow.EncodeSnapshot(s.Child.Snapshot())
	if err != nil {
		return Fail("subflow snapshot: "+err.Error(), false, flow.EffectUnknown)
	}
	// 以 string 存 checkpoint：[]byte 经 JSON 会变成 base64，恢复时无法直接解码。
	return Park(key, time.Time{}, string(raw)), nil
}

func checkpointBytes(v any) ([]byte, bool) {
	switch x := v.(type) {
	case []byte:
		return x, true
	case string:
		return []byte(x), true
	default:
		return nil, false
	}
}

func (s *Subflow) childWaitKey() string {
	for _, act := range s.Child.Inst.Acts {
		if act.Status == flow.ActWaiting && act.WaitKey != "" {
			return act.WaitKey
		}
	}
	return ""
}

func childOutput(e *flow.Engine) any {
	for _, act := range e.Inst.Acts {
		if act.Node == e.Def.Complete {
			return act.Output
		}
	}
	return nil
}
