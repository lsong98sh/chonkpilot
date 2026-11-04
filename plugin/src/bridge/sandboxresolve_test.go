package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// SANDBOX-WRITE-1 P2：`plugin/v1/sandbox.resolve{work_dir}` 的返回形状与失败语义。
func TestHandleSandboxResolve(t *testing.T) {
	s := New(Options{})
	var gotWorkDir string
	s.SetPluginHooks(PluginHooks{SandboxResolve: func(workDir string) ([]string, error) {
		gotWorkDir = workDir
		return []string{`E:\proj\a`, `E:\proj\a\.chonkpilot\tmp`}, nil
	}})

	res, err := s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`))
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if gotWorkDir != `E:\proj\a` {
		t.Fatalf("work_dir 透传不符: %q", gotWorkDir)
	}
	dirs, _ := res.(map[string]any)["writable_dirs"].([]string)
	if len(dirs) != 2 || dirs[0] != `E:\proj\a` {
		t.Fatalf("writable_dirs = %#v", res)
	}

	// 宿主实现返回裸 nil → 归一为空数组（插件侧不用判 null）。
	s.SetPluginHooks(PluginHooks{SandboxResolve: func(string) ([]string, error) { return nil, nil }})
	res, err = s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\b"}`))
	if err != nil {
		t.Fatalf("resolve nil: %v", err)
	}
	if dirs, ok := res.(map[string]any)["writable_dirs"].([]string); !ok || dirs == nil {
		t.Fatalf("nil 应归一为空数组: %#v", res)
	}

	// 宿主实现失败 → 桥错误（插件据此 fail-open + 留痕）。
	s.SetPluginHooks(PluginHooks{SandboxResolve: func(string) ([]string, error) {
		return nil, errors.New("security 读取失败")
	}})
	if _, err := s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`)); err == nil {
		t.Fatal("宿主实现失败应回错误")
	}
}

// 缺 work_dir / 未注入实现 → 明确错误（不静默返回空白名单）。
func TestHandleSandboxResolveErrors(t *testing.T) {
	s := New(Options{})
	if _, err := s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{}`)); err == nil {
		t.Fatal("缺 work_dir 须报错")
	}
	if _, err := s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"E:\\proj\\a"}`)); err == nil {
		t.Fatal("未注入宿实现须报错（method not found）")
	}
	if _, err := s.handleSandboxResolve(context.Background(), nil, json.RawMessage(`{"work_dir":"  "}`)); err == nil {
		t.Fatal("空白 work_dir 须报错")
	}
}
