// engineclient 是「manifest 插件 → 既有常驻引擎（legacy pluginhost）」的通用桥接客户端。
//
// 用途：browser / desktop 等插件把业务留在引擎 exe 里，插件只做 MCP/UI 桥接。
// 协议（src/lib/mcp-tools/internal/pluginproto）：一行一 JSON
//
//	请求 {"id","endpoint","params"}；应答 {"id","ok","result"|"error"}
//	endpoint ∈ start / stop / operation / ping / shutdown
//
// 约定：**每次调用新建连接**（引擎按连接串行处理），避免多路复用错帧。
package engineclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lsong98sh/chonkpilot-plugin-framework/protocol"
)

// Options 是引擎客户端参数。
type Options struct {
	// Root 是引擎 exe 所在目录（缺省 = 插件目录，由调用方传 CHONKPILOT_PLUGIN_ROOT）。
	Root string
	// Exe 是引擎可执行文件名（如 chonkpilot-browser-plugin.exe）。
	Exe string
	// SocketName 是缺省 socket 文件名（如 browser.sock）；与 Socket 二选一。
	SocketName string
	// Socket 是显式 socket 路径（优先于 SocketName）。
	Socket string
	// Args 是拉起引擎时的额外参数（-socket 由本包自动追加）。
	Args []string
	// Timeout 是单次调用超时（缺省 120s）。
	Timeout time.Duration
	// StartTimeout 是拉起后等待就绪的上限（缺省 25s）。
	StartTimeout time.Duration
	// Logf 用于诊断输出（可为 nil）。
	Logf func(format string, args ...any)
}

// Client 是引擎客户端（并发安全）。
type Client struct {
	opts Options
	seq  int64
	mu   sync.Mutex // 保护 spawn / starting（避免并发重复拉起）
	// starting = 当前在飞的「拉起 + 就绪探测」（nil = 无）。并发 Ensure 复用同一 startup，
	// 不再各自 spawn（保留原先「锁内二次 ping」的语义，并消除重复 spawn 窗口）。
	starting *startupState

	// pingFn / spawnFn 是测试注入点（nil = 真实 UDS ping / exec spawn）。
	pingFn  func(ctx context.Context) error
	spawnFn func() error
}

// startupState 是一次「拉起 + 等待引擎就绪」的共享结果。
type startupState struct {
	ready chan struct{} // 探测结束（成功 / 失败 / 超时）时 close
	err   error         // 探测结果；nil = 就绪
}

// New 构造引擎客户端。
func New(o Options) *Client {
	if o.Timeout <= 0 {
		o.Timeout = 120 * time.Second
	}
	if o.StartTimeout <= 0 {
		o.StartTimeout = 25 * time.Second
	}
	if o.Socket == "" && o.SocketName != "" {
		o.Socket = DefaultSocket(o.SocketName)
	}
	return &Client{opts: o}
}

// Socket 返回当前使用的 socket 路径。
func (c *Client) Socket() string { return c.opts.Socket }

// DefaultSocket 与既有引擎的缺省路径一致：%LOCALAPPDATA%\chonkpilot\plugins\<name>。
func DefaultSocket(name string) string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "chonkpilot", "plugins", name)
}

// ping 探测引擎是否在监听（测试可替换 pingFn）。
func (c *Client) ping(ctx context.Context) error {
	if c.pingFn != nil {
		return c.pingFn(ctx)
	}
	_, err := c.Call(ctx, "ping", nil)
	return err
}

// spawnProcess 拉起引擎进程（测试可替换 spawnFn）。
func (c *Client) spawnProcess() error {
	if c.spawnFn != nil {
		return c.spawnFn()
	}
	return c.spawn()
}

// Ensure 保证引擎在监听（事件驱动，异步改造 §10.1）：
//
//	① 先 ping 一次（已就绪直接返回）；
//	② 未就绪 → 由一个共享 startup 在**后台 goroutine** 里 spawn + 退避探测就绪
//	  （100ms → 200ms → … → 1s），探测结果写回 ready 通道；
//	③ 本调用只 select(ready / ctx / StartTimeout 单个 timer)，**不再固定 Sleep 300ms**。
//
// 并发 Ensure 复用同一 startup（锁内二次 ping + starting 检查），不会重复 spawn。
func (c *Client) Ensure(ctx context.Context) error {
	if c.ping(ctx) == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	// 二次检查：并发调用时可能已被另一个 goroutine 拉起。
	if c.ping(ctx) == nil {
		c.mu.Unlock()
		return nil
	}
	st := c.starting
	launch := st == nil
	if launch {
		st = &startupState{ready: make(chan struct{})}
		c.starting = st
	}
	c.mu.Unlock()

	if launch {
		go c.startup(st)
	}

	timer := time.NewTimer(c.opts.StartTimeout)
	defer func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()
	select {
	case <-st.ready:
		return st.err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return fmt.Errorf("引擎未就绪（exe=%s socket=%s）", c.opts.Exe, c.opts.Socket)
	}
}

// startup 是后台「拉起 + 就绪探测」goroutine：每次探测间隔指数退避（100ms → 1s 封顶），
// 成功 / 失败 / StartTimeout 到点 → finishStartup（close ready，唤醒全部等待者）。
func (c *Client) startup(st *startupState) {
	if err := c.spawnProcess(); err != nil {
		c.finishStartup(st, err)
		return
	}
	backoff := 100 * time.Millisecond
	const maxBackoff = time.Second
	// 探测总预算 = StartTimeout：每次 ping 的拨号/读写也受此 ctx deadline 约束，
	// 避免单次 Call 的 120s Timeout 盖过就绪上限。
	probeCtx, cancel := context.WithTimeout(context.Background(), c.opts.StartTimeout)
	defer cancel()
	deadline := time.NewTimer(c.opts.StartTimeout)
	defer func() {
		if !deadline.Stop() {
			select {
			case <-deadline.C:
			default:
			}
		}
	}()

	for {
		if c.ping(probeCtx) == nil {
			c.finishStartup(st, nil)
			return
		}
		wait := time.NewTimer(backoff)
		select {
		case <-wait.C:
		case <-deadline.C:
			_ = wait.Stop()
			c.finishStartup(st, fmt.Errorf("引擎未就绪（exe=%s socket=%s）", c.opts.Exe, c.opts.Socket))
			return
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// finishStartup 收口共享 startup：写结果、清空 starting（后续 Ensure 可重新拉起）、close ready。
func (c *Client) finishStartup(st *startupState, err error) {
	c.mu.Lock()
	if c.starting == st {
		c.starting = nil
	}
	st.err = err
	c.mu.Unlock()
	close(st.ready)
}

func (c *Client) spawn() error {
	exe := c.opts.Exe
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(c.opts.Root, exe)
	}
	if _, err := os.Stat(exe); err != nil {
		return fmt.Errorf("引擎缺失: %s", exe)
	}
	args := append(append([]string{}, c.opts.Args...), "-socket", c.opts.Socket)
	cmd := exec.Command(exe, args...)
	cmd.Dir = filepath.Dir(exe)
	// 引擎 exe 为 console 子系统：隐藏控制台窗口（不影响 UDS 通信）。
	cmd.SysProcAttr = protocol.SysProcAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动引擎失败: %w", err)
	}
	if c.opts.Logf != nil {
		c.opts.Logf("engine spawned: %s (pid=%d, socket=%s)", exe, cmd.Process.Pid, c.opts.Socket)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

type frame struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	Params   any    `json:"params,omitempty"`
}

type reply struct {
	ID     string         `json:"id"`
	OK     bool           `json:"ok"`
	Result map[string]any `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Call 执行一次引擎调用（start/stop/operation/ping）。
func (c *Client) Call(ctx context.Context, endpoint string, params any) (map[string]any, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, "unix", c.opts.Socket)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	deadline := time.Now().Add(c.opts.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)

	id := strconv.FormatInt(atomic.AddInt64(&c.seq, 1), 10)
	if err := json.NewEncoder(conn).Encode(frame{ID: id, Endpoint: endpoint, Params: params}); err != nil {
		return nil, err
	}
	var rep reply
	if err := json.NewDecoder(conn).Decode(&rep); err != nil {
		return nil, err
	}
	if !rep.OK {
		if rep.Error != nil {
			return nil, fmt.Errorf("%s: %s", rep.Error.Code, rep.Error.Message)
		}
		return nil, fmt.Errorf("%s 执行失败", endpoint)
	}
	if rep.Result == nil {
		rep.Result = map[string]any{}
	}
	return rep.Result, nil
}
