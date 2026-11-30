//go:build windows

package host

import (
	"testing"

	"github.com/lsong98sh/chonkpilot-framework/host/singleinstance"
)

// fakeActivationEnv 只实现 handleActivation 依赖的窗口面（不起真实窗口）。
type fakeActivationEnv struct {
	exact    []string
	any      []string
	hasExact bool
	hasAny   bool
}

func (f *fakeActivationEnv) ActivateProject(workDir string) bool {
	f.exact = append(f.exact, workDir)
	return f.hasExact
}

func (f *fakeActivationEnv) ActivateProjectAny(preferred string) bool {
	f.any = append(f.any, preferred)
	return f.hasAny
}

// TestHandleActivation：第二实例激活语义（2026-11-28 修订）——
// **只精确前置同 workdir 的窗口；没有就新开 webview**，不再回落到任意项目窗口。
func TestHandleActivation(t *testing.T) {
	cases := []struct {
		name      string
		cmd       singleinstance.Command
		hasExact  bool
		hasAny    bool
		wantExact []string
		wantAny   []string
		wantOpen  []string
	}{
		{
			name:      "同 workdir 窗口已开：只前置，不新开",
			cmd:       singleinstance.Command{Cmd: singleinstance.CmdActivate, WorkDir: `E:\work\demo`},
			hasExact:  true,
			wantExact: []string{`E:\work\demo`},
		},
		{
			name:      "同 workdir 未开：直接新开 webview（即使别的项目窗口开着）",
			cmd:       singleinstance.Command{Cmd: singleinstance.CmdActivate, WorkDir: `E:\work\demo`},
			hasAny:    true,
			wantExact: []string{`E:\work\demo`},
			wantOpen:  []string{`E:\work\demo`},
		},
		{
			name:      "命令不带 workdir：回落启动 work_dir，未开则新开",
			cmd:       singleinstance.Command{Cmd: singleinstance.CmdActivate},
			wantExact: []string{`E:\startup`},
			wantOpen:  []string{`E:\startup`},
		},
		{
			name:    "命令与启动都无 workdir：兜底前置任一已开项目",
			cmd:     singleinstance.Command{Cmd: singleinstance.CmdActivate},
			hasAny:  true,
			wantAny: []string{""},
		},
		{
			name: "未知命令：忽略",
			cmd:  singleinstance.Command{Cmd: "unknown"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := &fakeActivationEnv{hasExact: tc.hasExact, hasAny: tc.hasAny}
			var opened []string
			startup := `E:\startup`
			if tc.name == "命令与启动都无 workdir：兜底前置任一已开项目" {
				startup = ""
			}
			handleActivation(env, func(dir string) error {
				opened = append(opened, dir)
				return nil
			}, startup, tc.cmd)
			assertStrings(t, "ActivateProject", env.exact, tc.wantExact)
			assertStrings(t, "ActivateProjectAny", env.any, tc.wantAny)
			assertStrings(t, "open", opened, tc.wantOpen)
		})
	}
}

func assertStrings(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s 调用 = %v，期望 %v", name, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s[%d] = %q，期望 %q", name, i, got[i], want[i])
		}
	}
}

// TestHandleActivationOpenErrorDoesNotPanic：打开失败只记日志，不 panic（第二实例已退出，无回执对象）。
func TestHandleActivationOpenErrorDoesNotPanic(t *testing.T) {
	env := &fakeActivationEnv{}
	handleActivation(env, func(string) error { return errTestOpen }, `E:\startup`,
		singleinstance.Command{Cmd: singleinstance.CmdActivate, WorkDir: `E:\work\demo`})
}

type testOpenError struct{}

func (testOpenError) Error() string { return "open failed" }

var errTestOpen = testOpenError{}
