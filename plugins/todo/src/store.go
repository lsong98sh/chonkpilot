// store.go —— prjusr 持久化（唯一存储位置：`plugins.todo.prjusr.items`）。
//
// 兼容约束（迁移前主仓核心实现的数据必须继续可读 / 可写）：
//   - 键：字段名 = `items`；宿主按 `plugins.<id>.prjusr.<field>` 路由到 prjusr 库；
//   - 值：条目数组 JSON.stringify 后的**字符串**（不是 JSON 数组对象）；
//   - 条目形状：`{id,text,done,createdAt,updatedAt}`（见 model.go）。
//
// 读写都经宿主能力面 `plugin/v1/config.prjusr.*`（插件不直连数据库）。
package main

import (
	"context"
	"encoding/json"
	"fmt"
)

// bridgeCaller 是宿主桥的窄接口（*pluginsdk.Plugin 实现；测试注入桩）。
type bridgeCaller interface {
	Call(ctx context.Context, method string, args any) (json.RawMessage, error)
}

// prjUsrStore 读写 prjusr 中的待办列表。
type prjUsrStore struct {
	call bridgeCaller
}

// prjUsrArgs 组装能力面入参：带上承载窗口 / 项目实例 id（prjusr 按实例的 work_dir 选库）。
func prjUsrArgs(instanceID string, extra map[string]any) map[string]any {
	args := make(map[string]any, len(extra)+1)
	for k, v := range extra {
		args[k] = v
	}
	if instanceID != "" {
		args["instance_id"] = instanceID
	}
	return args
}

// Load 读取当前项目-用户的待办列表（缺失 / 脏值 → 空列表）。
func (s *prjUsrStore) Load(ctx context.Context, instanceID string) ([]Item, error) {
	raw, err := s.call.Call(ctx, "plugin/v1/config.prjusr.get",
		prjUsrArgs(instanceID, map[string]any{"id": storageField}))
	if err != nil {
		return nil, fmt.Errorf("读取待办失败: %w", err)
	}
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析待办应答失败: %w", err)
	}
	return parseItems(out.Data, nowMillis()), nil
}

// Save 写入一份完整快照（整列表字符串；值超上限明确报错，不截断）。
func (s *prjUsrStore) Save(ctx context.Context, instanceID string, items []Item) error {
	value, err := encodeItems(sortItems(items))
	if err != nil {
		return err
	}
	_, err = s.call.Call(ctx, "plugin/v1/config.prjusr.set",
		prjUsrArgs(instanceID, map[string]any{"entries": map[string]any{storageField: value}}))
	if err != nil {
		return fmt.Errorf("保存待办失败: %w", err)
	}
	return nil
}
