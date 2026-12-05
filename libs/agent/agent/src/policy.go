package agent

// ── 策略（内核只定义契约；默认实现由 policies 模块提供） ─────────────
//
// 策略是**纯决策**：只读传入的事实，不发事件、不读写 Chat、不阻塞。
// 内核负责调用时机与作用域；宿主负责选择/替换实现。

// CancelPolicy 决定一次工具调用的取消模式（声明 → 模式）。
type CancelPolicy interface {
	CancelMode(meta ToolMeta) CancelMode
}

// ContinueInput 是一次「Finish=length 是否续写」的决策输入。
type ContinueInput struct {
	Finish    string // 固定为 RunFinishLength 语义（当前只有 length 触发）
	Continues int    // 本轮已续写次数
	Max       int    // 本轮续写上限（<=0 = 不续写）
	Enabled   bool   // 本轮是否开启续写
	Text      string // 宿主配置的续写文案（空 = 内核默认 ContinuePrompt）
}

// ContinueDecision 是续写决策结果。
type ContinueDecision struct {
	Continue bool
	Text     string
}

// ContinuePolicy 决定 Finish=length 时是否在同一 turn 内续写。
type ContinuePolicy interface {
	Continue(in ContinueInput) ContinueDecision
}

// Policies 是内核可替换策略集合；零值 = 全部走历史默认。
//
// 只放"内核自己拥有"的决策点；宿主算法（压缩/布局/路由/群聊/任务）
// 不属于内核契约，由宿主自行定义接口与装配。
type Policies struct {
	Cancel   CancelPolicy
	Continue ContinuePolicy
}

// DefaultToolMeta 返回工具未声明能力时的保守默认：等待期可插话、协作取消。
//
// 工具声明只能在此之上收窄（例如 ReadOnly / RiskIrreversible）。
func DefaultToolMeta() ToolMeta {
	return ToolMeta{WaitInterruptible: true, Risk: RiskMedium}
}

// ResolveCancelMode 按工具声明解析取消模式（声明只能收窄，默认沿用历史行为）：
//   - 不可逆 → cooperative（绝不 abort）
//   - 只读 → abort（不改外部状态，杀掉安全）
//   - 其余 → cooperative（历史默认）
func ResolveCancelMode(m ToolMeta) CancelMode {
	switch {
	case m.Risk == RiskIrreversible:
		return CancelCooperativeMode
	case m.ReadOnly:
		return CancelAbortMode
	default:
		return CancelCooperativeMode
	}
}
