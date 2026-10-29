package runner

import (
	"testing"
	"time"
)

// DefaultAutoContinueMax 是每次中断最多自动续写次数（`方式 B`，迁移前 `maxAutoContinue`）。
func TestDefaultAutoContinueMax(t *testing.T) {
	if DefaultAutoContinueMax != 3 {
		t.Fatalf("自动续写上限应为 3（与迁移前一致）：%d", DefaultAutoContinueMax)
	}
}

func TestDeriveAutoContinue(t *testing.T) {
	cfg := ContinueConfig{Enabled: true, Delay: 2 * time.Second, Text: "继续"}
	got := DeriveAutoContinue(cfg, false)
	if !got.Enabled || got.Delay != 2*time.Second || got.Text != "继续" || got.Max != DefaultAutoContinueMax {
		t.Fatalf("主轮次应原样生效：%+v", got)
	}
	// 子轮次（父链非空 / 子会话 / 干活子会话）强制关闭，其余参数保持不变。
	sub := DeriveAutoContinue(cfg, true)
	if sub.Enabled || sub.Delay != 2*time.Second || sub.Text != "继续" || sub.Max != DefaultAutoContinueMax {
		t.Fatalf("子轮次应仅关闭开关：%+v", sub)
	}
	// usr 配置关闭 → 主轮次也不开。
	off := DeriveAutoContinue(ContinueConfig{}, false)
	if off.Enabled {
		t.Fatalf("usr 关闭时不得开启：%+v", off)
	}
}

// TestAutoContinueEngineDelay：生产 `delay=0` = 立即续写，引擎零值表示「未设」→ 折成正的最小时长。
func TestAutoContinueEngineDelay(t *testing.T) {
	if got := (AutoContinue{Delay: 0}).EngineDelay(); got != time.Nanosecond {
		t.Fatalf("delay=0 应折成 time.Nanosecond：%v", got)
	}
	if got := (AutoContinue{Delay: -time.Second}).EngineDelay(); got != time.Nanosecond {
		t.Fatalf("负 delay 应折成 time.Nanosecond：%v", got)
	}
	if got := (AutoContinue{Delay: 600 * time.Second}).EngineDelay(); got != 600*time.Second {
		t.Fatalf("正 delay 应原样透传：%v", got)
	}
}
