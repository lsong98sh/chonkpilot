package taskx

import "context"

// Key 是域层私有的泛型 ctx extraData 键（业务 key 不进入外壳）。
//
// 不同 T 的 Key 即使 name 相同也是不同类型；同一 T 内请使用唯一 name。
type Key[T any] struct {
	name string
}

// NewKey 创建一个带名字的泛型上下文键。
func NewKey[T any](name string) Key[T] { return Key[T]{name: name} }

// With 返回携带 k=v 的派生 ctx。
func With[T any](ctx context.Context, k Key[T], v T) context.Context {
	return context.WithValue(ctx, k, v)
}

// Get 读取 k 对应的值；缺失或类型不符时 ok=false。
func Get[T any](ctx context.Context, k Key[T]) (T, bool) {
	v, ok := ctx.Value(k).(T)
	return v, ok
}
