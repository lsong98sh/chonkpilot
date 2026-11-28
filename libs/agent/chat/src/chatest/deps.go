// 便捷宿主装配（MOD-1 M8-C2；P4.2 后仅保留生产适配面仍在用的 fake）。
//
// Engine 删除后，Context/Store/Sink/Inbox/Clock 等引擎端口 fake 一并移除；
// 这里只留 LLM / Tools / Catalog 与轮次身份，供宿主适配层测试使用。
package chatest

import (
	chat "github.com/lsong98sh/chonkpilot-agent/chat"
)

// Deps 是一套内存 fake 宿主（字段可直接用于断言）。
type Deps struct {
	InstanceID string
	SessionID  string
	LLM        *LLM
	Tools      *Tools
	Catalog    *Catalog
}

// NewDeps 构造 fake 宿主：按调用序号预置的 LLM 脚本（scripts 可为空 → 每次 Step 返回 done(stop)）。
//
// systemPrompt/messages 参数为 engine 时代遗留（ContextProvider fake 已删除）；保留签名只为
// 不改动既有调用点，参数被忽略。
func NewDeps(instanceID, sessionID, _ string, _ []chat.Message, scripts ...[]chat.StepEvent) *Deps {
	return &Deps{
		InstanceID: instanceID,
		SessionID:  sessionID,
		LLM:        NewLLM(scripts...),
		Tools:      NewTools(),
		Catalog:    &Catalog{},
	}
}