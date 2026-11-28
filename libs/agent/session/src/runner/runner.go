// Package runner 是轮次运行器的**运行态与契约基座**（TURNRUN-1 批次 5，2H §3.1）。
//
// 归属（本包）：
//   - 运行态注册表键与容器：`turns` / `busy` / `asks`（进程内单例，按 instance 隔离）；
//   - 轮次生命周期：`Lifecycle`（`lifecycle.go`）与终态后续轮动作（`DecideFollowUp`）；
//   - 帧栈与插话相位：`Frame` / `Frames`（`frames.go`）；
//   - 自动续写参数推导（`ContinueConfig` → `AutoContinue`，`autocontinue.go`）；
//   - 终态映射（`DecideTerminal`，`terminal.go`）。
//
// 不归属：帧执行与 step 循环（chat）、MQ / data / gateway 搬运（llm/server 适配器）。
// 依赖白名单 = 标准库 + 本模块 + `chonkpilot-llm-types`。
package runner

// Key 组合运行态键：`<instance_id>\x00<id>`。
// instance_id 与 id（turn/session/ask）都不会含 NUL → 用作分隔符无歧义；空 instance 按原值组合，
// 不与「无 instance」混同。
func Key(instanceID, id string) string {
	return instanceID + "\x00" + id
}

// Registry 是运行态注册表（turns / busy / asks 共用）：键 = Key(instance, id)。
//
// 刻意声明为 map 别名：既有索引 / 遍历 / len 语义不变，迁移期零行为变更；
// 需要封装的访问一律走本包方法，禁止在调用方新增裸 map 操作。
type Registry[T any] map[string]T

// NewRegistry 返回已初始化的注册表。
func NewRegistry[T any]() Registry[T] { return make(Registry[T]) }

// Get 按键取值。
func (r Registry[T]) Get(key string) (T, bool) {
	v, ok := r[key]
	return v, ok
}

// Put 按键登记（覆盖）。
func (r Registry[T]) Put(key string, v T) { r[key] = v }

// Take 取走并注销（返回 (值, 是否命中)）。
func (r Registry[T]) Take(key string) (T, bool) {
	v, ok := r[key]
	if ok {
		delete(r, key)
	}
	return v, ok
}

// Delete 按键注销。
func (r Registry[T]) Delete(key string) { delete(r, key) }

// Len 返回登记数。
func (r Registry[T]) Len() int { return len(r) }
