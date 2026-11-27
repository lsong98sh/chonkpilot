// end_at_test.go —— 截止时间（ENDAT-1）：新增/校验 / 边界最后一轮 / 过期恢复停用。
package main

import (
	"context"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/lsong98sh/chonkpilot-plugin-framework/sdk"
)

func TestAddEndAtPersistsAndRejectsTooEarly(t *testing.T) {
	p, store := addTestPlugin(t, false)
	now := time.Now()
	res, err := p.add(context.Background(), map[string]any{
		"cron":   "*/5 * * * *",
		"end_at": now.Add(2 * time.Hour).Format("2006-01-02 15:04:05"),
		"action": map[string]any{"type": "notify", "param": "<b>x</b>"},
	}, pluginsdk.CallContext{})
	if err != nil {
		t.Fatalf("add(end_at): %v", err)
	}
	task := store.List()[0]
	if task.EndAt <= now.Unix() {
		t.Fatalf("end_at 未持久化：%+v", task)
	}
	view := res.(map[string]any)["task"].(map[string]any)
	if view["end_at"] == nil || view["end_at_local"] == nil {
		t.Fatalf("返回值应带 end_at / end_at_local：%v", view)
	}

	// end_at 早于首次执行时间 → 明确拒绝（不落死任务）。
	if _, err := p.add(context.Background(), map[string]any{
		"cron":   "*/5 * * * *",
		"end_at": now.Add(10 * time.Second).Format("2006-01-02 15:04:05"),
		"action": map[string]any{"type": "notify", "param": "<b>y</b>"},
	}, pluginsdk.CallContext{}); err == nil || !strings.Contains(err.Error(), "end_at 早于首次执行时间") {
		t.Fatalf("end_at 早于首次执行应拒绝：%v", err)
	}
	// end_at 已过 → 拒绝。
	if _, err := p.add(context.Background(), map[string]any{
		"cron":   "*/5 * * * *",
		"end_at": now.Add(-time.Hour).Format("2006-01-02 15:04:05"),
		"action": map[string]any{"type": "notify", "param": "<b>z</b>"},
	}, pluginsdk.CallContext{}); err == nil || !strings.Contains(err.Error(), "end_at 必须晚于当前时间") {
		t.Fatalf("过去的 end_at 应拒绝：%v", err)
	}
	if n := len(store.List()); n != 1 {
		t.Fatalf("失败调用不得落库：%d", n)
	}
}

// TestTickRunsBoundaryThenDisables：next_run_at == end_at 的那一轮照常执行；之后自动停用。
func TestTickRunsBoundaryThenDisables(t *testing.T) {
	s, store := newTestScheduler(t, &fakeNotifier{})
	now := time.Unix(1761900000, 0) // 整分钟
	s.now = func() time.Time { return now }
	endAt, err := nextRun("* * * * *", now)
	if err != nil {
		t.Fatalf("nextRun: %v", err)
	}
	task := sampleTask("ct_end")
	task.Cron = "* * * * *"
	task.NextRunAt = now.Unix()
	task.EndAt = endAt
	if err := store.Add(task); err != nil {
		t.Fatalf("Add: %v", err)
	}

	s.tick(now)
	s.wg.Wait()
	got, _ := store.Get("ct_end")
	if !got.Enabled || got.NextRunAt != endAt {
		t.Fatalf("边界那一轮应保留：enabled=%v next=%d want=%d", got.Enabled, got.NextRunAt, endAt)
	}

	// 边界时刻：允许执行最后一轮，随后因下一次 > end_at 停用。
	s.now = func() time.Time { return time.Unix(endAt, 0) }
	s.tick(time.Unix(endAt, 0))
	s.wg.Wait()
	got, _ = store.Get("ct_end")
	if got.Enabled || got.NextRunAt != 0 {
		t.Fatalf("过 end_at 应停用：enabled=%v next=%d", got.Enabled, got.NextRunAt)
	}
	if got.DisabledReason != ReasonEndAtReached {
		t.Fatalf("停用原因应为 end_at_reached：%q", got.DisabledReason)
	}
}

func TestRecoverDisablesPastEndAt(t *testing.T) {
	s, store := newTestScheduler(t, &fakeNotifier{})
	now := time.Unix(1761900000, 0)
	task := sampleTask("ct_recover_end")
	task.EndAt = now.Unix() - int64(s.cfg.Settings().MissedGraceSec) - 100
	if err := store.Add(task); err != nil {
		t.Fatalf("Add: %v", err)
	}
	s.Recover(now)
	got, _ := store.Get("ct_recover_end")
	if got.Enabled || got.NextRunAt != 0 || got.DisabledReason != ReasonEndAtReached {
		t.Fatalf("过期任务应停用：%+v", got)
	}
}

func TestToggleRefusesPastEndAt(t *testing.T) {
	// 直接复用 Toggle 的校验路径：任务 EndAt 已过 → 拒绝启用。
	p, store := addTestPlugin(t, false)
	task := sampleTask("ct_toggle_end")
	task.Enabled = false
	task.EndAt = time.Now().Unix() - 60
	if err := store.Add(task); err != nil {
		t.Fatalf("Add: %v", err)
	}
	_, err := p.setEnabled(map[string]any{"task_id": "ct_toggle_end"}, true)
	if err == nil || !strings.Contains(err.Error(), "已过截止时间") {
		t.Fatalf("过期任务应拒绝启用：%v", err)
	}
}
