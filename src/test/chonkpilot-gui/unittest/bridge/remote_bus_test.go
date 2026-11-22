// remote_bus_test.go — flash 远程总线模式（flash 薄壳）的桥接缝验证：
// **桥 + UDS 客户端（`uds.Client` 作总线）↔ UDS 前门**，不经内嵌 server/filesys。
//
// 覆盖（见 src/lib/gui/remote.go 与 19 §8.11）：
//  1. 桥启动即发 `instance-register`（经 UDS 到达 server）；连接须先 `instance-claim` 绑定实例；
//  2. 上行 `data-*` 经总线转发到 server 并经**事件回投**取回结果（persist 应答路径）；
//  3. 下行事件（`session-receive`）经 UDS → 桥 → `window.mq.emitRemote`（前端 type `llm-receive`）。
package bridge_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chonkpilot/chonkpilot-gui/bridge"
	"github.com/lsong98sh/chonkpilot-framework/host/core/mq"
	"github.com/lsong98sh/chonkpilot-framework/host/core/msgkeys"
	"github.com/lsong98sh/chonkpilot-framework/host/core/uds"
)

// fakeFront 是最小 UDS 前门：claim 绑定实例；data-* 经**事件回投**应答（模拟 persist reply）；
// 其余上行直答 OK。记录收到的上行主题供断言。
type fakeFront struct {
	srv      *uds.Server
	mu       sync.Mutex
	subjects []string
}

func startFakeFront(t *testing.T, path string) *fakeFront {
	t.Helper()
	f := &fakeFront{}
	f.srv = uds.NewServer(uds.ServerOptions{
		Path: path,
		OnRequest: func(c *uds.Conn, typ string, payload json.RawMessage) uds.Response {
			f.mu.Lock()
			f.subjects = append(f.subjects, typ)
			f.mu.Unlock()
			switch typ {
			case msgkeys.TopicInstanceClaim:
				c.SetInstance("i1")
				return uds.Response{OK: true, Result: map[string]any{
					msgkeys.InstanceClaimResultInstanceId: "i1",
					msgkeys.InstanceClaimResultWorkDir:    "C:/wd",
					msgkeys.InstanceClaimResultDataDir:    "C:/wd/.chonkpilot",
				}}
			case "data-demo-load":
				// UDS 是请求-应答：结果直接走 Response（uds.Client.Publish 会合成
				// {req_id,ok,result} 信封回投给本地订阅者 —— 与 in-process persist 的
				// 「同主题事件」对 dataViaPersist 等价）。若仍发事件，合成的空结果信封会先到，
				// 订阅者会以 nil 结果提前收敛（2026-11-22）。
				return uds.Response{OK: true, Result: map[string]any{"list": []any{"x"}}}
			default:
				return uds.Response{OK: true}
			}
		},
	})
	if err := f.srv.Start(); err != nil {
		t.Fatalf("uds server start: %v", err)
	}
	t.Cleanup(func() { _ = f.srv.Close() })
	return f
}

func (f *fakeFront) sawSubject(subject string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.subjects {
		if s == subject {
			return true
		}
	}
	return false
}

func (f *fakeFront) waitSubject(t *testing.T, subject string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.sawSubject(subject) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("前门未收到上行主题 %q（已收 %v）", subject, f.subjects)
}

func TestRemoteBusBridgeOverUDS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	f := startFakeFront(t, path)

	cli, err := uds.Dial(uds.ClientOptions{Path: path})
	if err != nil {
		t.Fatalf("uds dial: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	// 1) 连接先 claim（绑定实例）——否则其后 instance-register 缺连接身份。
	//    UDS 客户端无请求-应答（无 Emit）；Publish 为阻塞发送，错误即发送错误。
	claimBody, _ := json.Marshal(map[string]any{"user": "u", "work_dir": "C:/wd"})
	if err := cli.Publish(msgkeys.TopicInstanceClaim, claimBody); err != nil {
		t.Fatalf("instance-claim: %v", err)
	}

	var (
		evalMu  sync.Mutex
		scripts []string
	)
	br := bridge.New("i1", "C:/wd", "C:/wd/.chonkpilot", func(script string) {
		evalMu.Lock()
		scripts = append(scripts, script)
		evalMu.Unlock()
	}, cli) // 关键：总线 = uds.Client（远程总线模式）
	if err := br.Start(); err != nil {
		t.Fatalf("bridge start: %v", err)
	}
	t.Cleanup(br.CloseInstance)

	// 2) 桥启动即发 instance-register（经 UDS 到前门）。
	f.waitSubject(t, msgkeys.TopicInstanceRegister)

	// 3) 上行 data-* 经总线转发 → server 事件回投 → 桥收敛结果。
	res, errs := br.PublishEvent("data-demo-load", `{}`)
	if len(errs) > 0 {
		t.Fatalf("data-demo-load errs: %v", errs)
	}
	m, _ := res.(map[string]any)
	// 值级断言：fakeFront 回投 result.list=["x"]，桥收敛后须原样透传（不仅"非 nil"）。
	list, ok := m["list"].([]any)
	if !ok || len(list) != 1 || list[0] != "x" {
		t.Fatalf("data-demo-load result = %#v，want list=[\"x\"]（应经 UDS 事件回投取回）", res)
	}

	// 4) 下行事件（session-receive）→ 桥 → window.mq.emitRemote（前端 type llm-receive）。
	if !f.srv.SendEvent("i1", msgkeys.TopicSessionReceive, map[string]any{"instance_id": "i1", "session": "s"}) {
		t.Fatal("SendEvent 未命中实例连接")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evalMu.Lock()
		snapshot := append([]string(nil), scripts...)
		evalMu.Unlock()
		for _, script := range snapshot {
			const prefix = "window.mq.emitRemote("
			if !strings.HasPrefix(script, prefix) {
				continue
			}
			var env evalEnvelope
			body := strings.TrimSuffix(strings.TrimPrefix(script, prefix), ")")
			if json.Unmarshal([]byte(body), &env) != nil || env.Type != "llm-receive" {
				continue
			}
			// 值级断言：下行载荷须原样到达前端（session="s"；instance_id 也透传）。
			var payload map[string]any
			if json.Unmarshal([]byte(env.Payload), &payload) != nil {
				t.Fatalf("llm-receive payload 解析失败: %s", env.Payload)
			}
			if payload["session"] != "s" || payload["instance_id"] != "i1" {
				t.Fatalf("llm-receive 载荷未原样转发: %s（want session=s instance_id=i1）", env.Payload)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	evalMu.Lock()
	defer evalMu.Unlock()
	t.Fatalf("未收到转发给前端的事件脚本（llm-receive）；已收 %v", scripts)
}

// 编译期断言：uds.Client 满足 mq.Bus（桥的总线接口）——远程总线模式的类型前提。
var _ mq.Bus = (*uds.Client)(nil)

// TestBridgeInstanceRegisterCarriesUser：桥启动即发的 `instance-register` 必须携带**必填**
// `user`（61 §4.1 ⑤；`instance-bring-to-top` 跨用户判定依赖该字段）。
func TestBridgeInstanceRegisterCarriesUser(t *testing.T) {
	bus, err := mq.New(mq.Options{Prefix: "chonk."})
	if err != nil {
		t.Fatalf("mq.New: %v", err)
	}
	t.Cleanup(func() { _ = bus.Close() })

	got := make(chan map[string]any, 1)
	sub, err := bus.On(msgkeys.TopicInstanceRegister, 0, func(_ context.Context, _ string, v *mq.Value) error {
		var m map[string]any
		_ = json.Unmarshal(v.Payload, &m)
		select {
		case got <- m:
		default:
		}
		return nil
	})
	if err != nil {
		t.Fatalf("bus.On: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })

	br := bridge.New("i1", "C:/wd", "C:/wd/.chonkpilot", func(string) {}, bus)
	if err := br.Start(); err != nil {
		t.Fatalf("bridge start: %v", err)
	}
	select {
	case m := <-got:
		if s, _ := m[msgkeys.InstanceRegisterEventUser].(string); strings.TrimSpace(s) == "" {
			t.Fatalf("instance-register 缺必填 user: %#v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 instance-register")
	}
}
