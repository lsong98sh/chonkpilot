// tools.register / unregister 的桥转发语义（G-83 ②，2026-10-31）：
// 注册**必须等待 gateway 应答**（拿到 {kind,name,registered} 或错误），不得按「命令类」
// 立即 ack —— 否则 gateway 拒绝 / 未就绪会被插件误判为注册成功，工具静默缺失。
package bridge

import (
	"context"
	"errors"
	"testing"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
)

func TestToolsRegisterNotCommand(t *testing.T) {
	for _, m := range []string{"plugin/v1/tools.register", "plugin/v1/tools.unregister"} {
		if commandMethods[m] {
			t.Fatalf("%s 不应是命令类：注册/注销必须拿到 gateway 真实应答", m)
		}
	}
}

// TestForwardMQRegisterPropagatesGatewayError：gateway 拒绝注册 → 桥调用返回错误
// （而不是 {accepted:true}）。
func TestForwardMQRegisterPropagatesGatewayError(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	if _, err := bus.On("mcp-tools-register", 0, func(_ context.Context, _ string, _ *mq.Value) error {
		return errors.New("登记不通过（重名）")
	}); err != nil {
		t.Fatalf("订阅: %v", err)
	}

	res, err := forwardMQ(context.Background(), bus, "mcp-tools-register", commandMethods["plugin/v1/tools.register"],
		[]byte(`{"name":"demo_tool"}`))
	if err == nil {
		t.Fatalf("gateway 拒绝时应返回错误，实际 = %+v", res)
	}
}

// TestForwardMQRegisterReturnsGatewayResult：gateway 成功 → 桥调用返回真实结果。
func TestForwardMQRegisterReturnsGatewayResult(t *testing.T) {
	bus, err := mq.New(mq.Options{})
	if err != nil {
		t.Fatalf("bus: %v", err)
	}
	defer bus.Close()

	if _, err := bus.On("mcp-tools-register", 0, func(_ context.Context, _ string, v *mq.Value) error {
		v.Result = map[string]any{"kind": "tool", "name": "demo_tool", "registered": true}
		return nil
	}); err != nil {
		t.Fatalf("订阅: %v", err)
	}

	res, err := forwardMQ(context.Background(), bus, "mcp-tools-register", commandMethods["plugin/v1/tools.register"],
		[]byte(`{"name":"demo_tool"}`))
	if err != nil {
		t.Fatalf("注册成功不应报错: %v", err)
	}
	m, _ := res.(map[string]any)
	if m["registered"] != true || m["name"] != "demo_tool" {
		t.Fatalf("应返回 gateway 真实结果，实际 = %+v", res)
	}
}
