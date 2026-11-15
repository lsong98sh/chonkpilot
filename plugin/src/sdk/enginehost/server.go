package enginehost

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ContextOptions 是 start 的参数。
type ContextOptions struct {
	Purpose     string `json:"purpose"`
	Profile     string `json:"profile"`
	Headless    bool   `json:"headless"`
	Debug       bool   `json:"debug"`
	ConsoleSink string `json:"consoleSink"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	URL         string `json:"url"`
	// InstanceID / Session 是 context 的归属（可选；空 = 旧调用方，不做归属校验）。
	// 插件在 start 时带上，后续 stop / operation 必须带一致值，禁止跨实例复用 context。
	InstanceID string `json:"instance_id,omitempty"`
	Session    string `json:"session,omitempty"`
	// Meta 是插件私有参数（browser 未用；desktop 用它传 title/class/hwnd 绑定目标窗口）。
	Meta map[string]any `json:"meta,omitempty"`
}

// Engine 是一个引擎会话（WebView2 / Win32 实现由插件提供）。
type Engine interface {
	Do(action string, args map[string]any) (map[string]any, error)
	Close() error
}

// Options 是服务端配置。
type Options struct {
	SocketPath  string
	IdleTimeout time.Duration
	MaxContexts int
	// JanitorInterval 是空闲扫描周期（缺省 1 分钟；测试可调小）。
	JanitorInterval time.Duration
	// EngineName 是 start 响应里的引擎标识（如 "webview2" / "win32"；空 = 不带该字段）。
	EngineName string
	Logf       func(format string, args ...any)
	NewEngine  func(ContextOptions) (Engine, error)
}

// entry 是池中的一个 context。
type entry struct {
	id       string
	purpose  string
	instance string // 归属实例（空 = 旧调用方）
	session  string // 归属会话（instance 为空时的次要归属）
	engine   Engine
	mu       sync.Mutex // 串行化同一 context 上的 operation
	lastUsed time.Time
}

// ownedBy 判定请求方是否有权操作本 context。
//
// 归属规则（instance 优先，session 兜底；entry 无归属 = 旧调用方，兼容放行）：
//   - entry 记录了 instance → 请求 instance 必须完全一致；
//   - 否则 entry 记录了 session → 请求 session 必须完全一致；
//   - 都没有 → 放行（desktop 等未改造调用方）。
func (e *entry) ownedBy(instance, session string) bool {
	if e.instance != "" {
		return instance == e.instance
	}
	if e.session != "" {
		return session == e.session
	}
	return true
}

// Server 是 UDS 服务端。
type Server struct {
	opts Options

	ln net.Listener

	mu      sync.Mutex
	entries map[string]*entry
	seq     int
	closed  bool
	started time.Time

	closeCh chan struct{}
	wg      sync.WaitGroup
}

// New 构造服务端（未监听）。
func New(opts Options) *Server {
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = 10 * time.Minute
	}
	if opts.MaxContexts <= 0 {
		opts.MaxContexts = 8
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	return &Server{
		opts:    opts,
		entries: map[string]*entry{},
		closeCh: make(chan struct{}),
		started: time.Now(),
	}
}

// Start 开始监听（非阻塞）。
func (s *Server) Start() error {
	path := s.opts.SocketPath
	if path == "" {
		path = DefaultSocketPath()
	}
	if len(path) > 100 {
		// Windows AF_UNIX 路径上限约 108 字节；超限换短路径，避免 listen 失败。
		path = filepath.Join(os.TempDir(), "chonkpilot-engine.sock")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// 陈旧 socket：能拨通则说明已有活实例，拒绝重复启动；否则删掉重建。
	if c, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
		_ = c.Close()
		return fmt.Errorf("another engine is already listening on %s", path)
	}
	_ = os.Remove(path)

	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", path, err)
	}
	s.ln = ln
	s.opts.SocketPath = path
	s.opts.Logf("engine listening on %s", path)

	s.wg.Add(2)
	go s.acceptLoop()
	go s.janitor()
	return nil
}

// SocketPath 返回实际监听路径。
func (s *Server) SocketPath() string { return s.opts.SocketPath }

// Close 关闭服务并释放全部 context。
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	entries := s.entries
	s.entries = map[string]*entry{}
	s.mu.Unlock()

	close(s.closeCh)
	if s.ln != nil {
		_ = s.ln.Close()
	}
	for _, e := range entries {
		_ = e.engine.Close()
	}
	s.wg.Wait()
	if s.opts.SocketPath != "" {
		_ = os.Remove(s.opts.SocketPath)
	}
	return nil
}

// acceptLoop 接收连接。
func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.closeCh:
				return
			default:
				s.opts.Logf("accept: %v", err)
				return
			}
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(conn)
		}()
	}
}

// serve 处理一条连接上的多帧请求。
func (s *Server) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReaderSize(conn, 64<<10)
	for {
		req, err := ReadRequest(r)
		if err != nil {
			if err.Error() != "EOF" {
				_ = WriteResponse(conn, Fail("", CodeBadRequest, err.Error()))
			}
			return
		}
		resp := s.dispatch(req)
		if err := WriteResponse(conn, resp); err != nil {
			return
		}
		if req.Endpoint == EndpointShutdown {
			go func() { _ = s.Close(); os.Exit(0) }()
			return
		}
	}
}

// dispatch 按端点分发。
func (s *Server) dispatch(req *Request) *Response {
	switch req.Endpoint {
	case EndpointStart:
		return s.handleStart(req)
	case EndpointStop:
		return s.handleStop(req)
	case EndpointOperation:
		return s.handleOperation(req)
	case EndpointPing:
		return s.handlePing(req)
	case EndpointShutdown:
		return OK(req.ID, map[string]any{"closing": true})
	default:
		return Fail(req.ID, CodeUnknownEndpoint, "unknown endpoint: "+req.Endpoint)
	}
}

// handleStart 建立一个 context。
func (s *Server) handleStart(req *Request) *Response {
	var opts ContextOptions
	if err := DecodeParams(req.Params, &opts); err != nil {
		return Fail(req.ID, CodeBadRequest, err.Error())
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Fail(req.ID, CodeInternal, "server closing")
	}
	if len(s.entries) >= s.opts.MaxContexts {
		s.mu.Unlock()
		return Fail(req.ID, CodeTooManyContexts,
			fmt.Sprintf("max contexts reached (%d); stop an idle context first", s.opts.MaxContexts))
	}
	s.seq++
	id := fmt.Sprintf("ctx-%d", s.seq)
	s.mu.Unlock()

	engine, err := s.opts.NewEngine(opts)
	if err != nil {
		return Fail(req.ID, CodeStartFailed, err.Error())
	}
	e := &entry{id: id, purpose: opts.Purpose, instance: opts.InstanceID, session: opts.Session, engine: engine, lastUsed: time.Now()}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = engine.Close()
		return Fail(req.ID, CodeInternal, "server closing")
	}
	s.entries[id] = e
	s.mu.Unlock()

	s.opts.Logf("context %s started (purpose=%q)", id, opts.Purpose)
	out := map[string]any{
		"context_id": id,
		"purpose":    opts.Purpose,
	}
	if s.opts.EngineName != "" {
		out["engine"] = s.opts.EngineName
	}
	return OK(req.ID, out)
}

// handleStop 结束一个 context。
func (s *Server) handleStop(req *Request) *Response {
	var p struct {
		ContextID  string `json:"context_id"`
		InstanceID string `json:"instance_id"`
		Session    string `json:"session"`
	}
	if err := DecodeParams(req.Params, &p); err != nil {
		return Fail(req.ID, CodeBadRequest, err.Error())
	}
	if p.ContextID == "" {
		return Fail(req.ID, CodeBadRequest, "context_id is required")
	}
	s.mu.Lock()
	e, ok := s.entries[p.ContextID]
	if ok && !e.ownedBy(p.InstanceID, p.Session) {
		s.mu.Unlock()
		return Fail(req.ID, CodeForbidden, "context belongs to another instance/session: "+p.ContextID)
	}
	if ok {
		delete(s.entries, p.ContextID)
	}
	s.mu.Unlock()
	if !ok {
		return Fail(req.ID, CodeUnknownContext, "unknown context: "+p.ContextID)
	}
	if err := e.engine.Close(); err != nil {
		return Fail(req.ID, CodeOperationFailed, err.Error())
	}
	s.opts.Logf("context %s stopped", p.ContextID)
	return OK(req.ID, map[string]any{"closed": true, "context_id": p.ContextID})
}

// handleOperation 执行一个原子动作。
func (s *Server) handleOperation(req *Request) *Response {
	var p struct {
		ContextID  string         `json:"context_id"`
		Action     string         `json:"action"`
		Args       map[string]any `json:"args"`
		InstanceID string         `json:"instance_id"`
		Session    string         `json:"session"`
	}
	if err := DecodeParams(req.Params, &p); err != nil {
		return Fail(req.ID, CodeBadRequest, err.Error())
	}
	if p.ContextID == "" || p.Action == "" {
		return Fail(req.ID, CodeBadRequest, "context_id and action are required")
	}
	s.mu.Lock()
	e, ok := s.entries[p.ContextID]
	if ok && !e.ownedBy(p.InstanceID, p.Session) {
		s.mu.Unlock()
		return Fail(req.ID, CodeForbidden, "context belongs to another instance/session: "+p.ContextID)
	}
	s.mu.Unlock()
	if !ok {
		return Fail(req.ID, CodeUnknownContext,
			"unknown or expired context: "+p.ContextID)
	}

	e.mu.Lock()
	e.lastUsed = time.Now()
	result, err := e.engine.Do(p.Action, p.Args)
	e.lastUsed = time.Now()
	e.mu.Unlock()

	if err != nil {
		return Fail(req.ID, CodeOperationFailed, err.Error())
	}
	if result == nil {
		result = map[string]any{}
	}
	result["context_id"] = p.ContextID
	return OK(req.ID, result)
}

// handlePing 返回健康信息。
func (s *Server) handlePing(req *Request) *Response {
	s.mu.Lock()
	n := len(s.entries)
	s.mu.Unlock()
	return OK(req.ID, map[string]any{
		"ok":       true,
		"contexts": n,
		"uptime_s": int(time.Since(s.started).Seconds()),
		"idle_s":   int(s.opts.IdleTimeout.Seconds()),
		"socket":   s.opts.SocketPath,
	})
}

// janitor 回收空闲超过 IdleTimeout 的 context（只关 context，不杀进程）。
func (s *Server) janitor() {
	defer s.wg.Done()
	interval := s.opts.JanitorInterval
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.closeCh:
			return
		case <-ticker.C:
			now := time.Now()
			var expired []*entry
			s.mu.Lock()
			for id, e := range s.entries {
				if now.Sub(e.lastUsed) < s.opts.IdleTimeout {
					continue
				}
				// TryLock 成功 = 当前没有 operation 在跑，可安全回收。
				if e.mu.TryLock() {
					e.mu.Unlock()
					delete(s.entries, id)
					expired = append(expired, e)
				}
			}
			s.mu.Unlock()
			for _, e := range expired {
				_ = e.engine.Close()
				s.opts.Logf("context %s reclaimed after %s idle", e.id, s.opts.IdleTimeout)
			}
		}
	}
}

// DefaultSocketPath 返回默认 UDS 路径（与既有引擎一致：browser.sock）。
func DefaultSocketPath() string {
	if p := os.Getenv("CHONK_BROWSER_SOCK"); p != "" {
		return p
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "chonkpilot", "plugins", "browser.sock")
}

// NormalizeAction 归一化动作名（大小写/连字符）。
func NormalizeAction(a string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(a), "-", "_"))
}
