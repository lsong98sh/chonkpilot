package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// SANDBOX-WRITE-1 P3：`plugin/v1/workdir.ensure{work_dir, hidden?}` 的返回形状与失败语义。
func TestHandleWorkdirEnsure(t *testing.T) {
	s := New(Options{})
	var gotDir string
	var gotHidden bool
	s.SetPluginHooks(PluginHooks{WorkdirEnsure: func(workDir string, hidden bool) (WorkdirEnsureResult, error) {
		gotDir, gotHidden = workDir, hidden
		return WorkdirEnsureResult{InstanceID: "ins-1", WorkDir: workDir, Opened: true}, nil
	}})

	res, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a","hidden":true}`))
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if gotDir != `E:\proj\a` || !gotHidden {
		t.Fatalf("入参透传不符: dir=%q hidden=%v", gotDir, gotHidden)
	}
	m, _ := res.(map[string]any)
	if m["instance_id"] != "ins-1" || m["work_dir"] != `E:\proj\a` || m["opened"] != true {
		t.Fatalf("返回形状不符: %#v", res)
	}

	// hidden 缺省 = true（定时任务口径：窗口不弹出）。
	s.SetPluginHooks(PluginHooks{WorkdirEnsure: func(_ string, hidden bool) (WorkdirEnsureResult, error) {
		gotHidden = hidden
		return WorkdirEnsureResult{InstanceID: "ins-1", Opened: false}, nil
	}})
	res, err = s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\b"}`))
	if err != nil {
		t.Fatalf("ensure 缺省 hidden: %v", err)
	}
	if !gotHidden {
		t.Fatal("hidden 缺省应为 true")
	}
	// 宿主未回 work_dir → 回填入参。
	if m, _ := res.(map[string]any); m["work_dir"] != `E:\proj\b` || m["opened"] != false {
		t.Fatalf("work_dir 回填 / opened 不符: %#v", res)
	}

	// 显式 hidden=false → 透传（可见方式打开）。
	s.SetPluginHooks(PluginHooks{WorkdirEnsure: func(_ string, hidden bool) (WorkdirEnsureResult, error) {
		gotHidden = hidden
		return WorkdirEnsureResult{InstanceID: "ins-2"}, nil
	}})
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\c","hidden":false}`)); err != nil {
		t.Fatalf("ensure hidden=false: %v", err)
	}
	if gotHidden {
		t.Fatal("hidden=false 应原样透传")
	}
}

// 失败语义：宿主实现失败 / 空实例 id / 缺 work_dir / 未注入实现 → 一律明确错误（不静默成功）。
func TestHandleWorkdirEnsureErrors(t *testing.T) {
	s := New(Options{})
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("缺 work_dir 须报错")
	}
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"  "}`)); err == nil {
		t.Fatal("空白 work_dir 须报错")
	}
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`)); err == nil {
		t.Fatal("未注入宿主实现须报错（method not found）")
	}
	s.SetPluginHooks(PluginHooks{WorkdirEnsure: func(string, bool) (WorkdirEnsureResult, error) {
		return WorkdirEnsureResult{}, errors.New("等待 instance-register 超时（15s）")
	}})
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`)); err == nil {
		t.Fatal("宿主实现失败应回错误")
	}
	s.SetPluginHooks(PluginHooks{WorkdirEnsure: func(string, bool) (WorkdirEnsureResult, error) {
		return WorkdirEnsureResult{Opened: true}, nil
	}})
	if _, err := s.handleWorkdirEnsure(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`)); err == nil {
		t.Fatal("空实例 id 须报错（不得静默返回空实例）")
	}
}
