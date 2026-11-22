package llmtest

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/lsong98sh/chonkpilot-framework/host/core/buscall"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
)

// 总线 promise 退场（2026-11-19）：事件走 Publish（同步派发，旧 `Emit(...).Wait()` 的
// 屏障语义不变）；请求-应答走 buscall（请求注入 req_id，应答按 req_id 路由）。

const testCallTimeout = 8 * time.Second

// pubTopic 发布一条事件 / 屏障消息（payload 兼容 []byte 与任意可 JSON 值）。
func pubTopic(t *testing.T, bus mq.Bus, subject string, payload any) {
	t.Helper()
	var raw []byte
	switch v := payload.(type) {
	case []byte:
		raw = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s: marshal: %v", subject, err)
		}
		raw = b
	}
	if err := bus.Publish(subject, raw); err != nil {
		t.Fatalf("%s: publish: %v", subject, err)
	}
}

// callTopic 经内存总线驱动一个 server 方法面，返回 result（buscall 已 JSON 解码为 map）。
func callTopic(t *testing.T, bus mq.Bus, topic string, payload map[string]any) map[string]any {
	t.Helper()
	res, err := callTopicErr(t, bus, topic, payload)
	if err != nil {
		t.Fatalf("%s: %v", topic, err)
	}
	m, _ := res.(map[string]any)
	if m == nil {
		t.Fatalf("%s: result 不是对象: %T", topic, res)
	}
	return m
}

// callTopicErr 同 callTopic，但把错误交给调用方断言（用于失败路径）。
func callTopicErr(t *testing.T, bus mq.Bus, topic string, payload map[string]any) (any, error) {
	t.Helper()
	c := buscall.New(bus)
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), testCallTimeout)
	defer cancel()
	return c.CallWithTimeout(ctx, testCallTimeout, topic, payload)
}
