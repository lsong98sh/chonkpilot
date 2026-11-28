// configprjusr.go —— prjusr 层「插件自身配置」能力面（G-82①，2026-10-31）。
//
// 层语义：`usr` / `prj` / `prjusr` 三级插件配置并存——usr 层见 configuser.go、prj 层见
// capabilities.go 的 `config.project.*`、**prjusr 层 = 本文件**（本机本项目，跟随工作目录走）。
//
// 键口径：调用方键 `<field>` → 实际存储键 **`plugins.<id>.prjusr.<field>`**；数据层按该前缀
// 路由到 prjusr（`data internal/config/guistate.go isLocalRuntimeKey`），读侧 prjusr 覆盖 prj。
// **消息面零变更**：仍复用 `data-prj-config-{list,load,save,delete}`（无新增主题 / 字段）。
//
// 两条硬约束（与 usr 层同口径）：
//  1. 键前缀由桥会话身份推导（`plugins.<id>.prjusr.`），调用方不得声明；越界 → `config_key_forbidden`。
//  2. 读侧只回调用方自己的 prjusr 键（插件拿不到别的插件 / 团队 prj 配置）。
package bridge

import (
	"context"
	"encoding/json"
	"strings"

	mq "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/bus"
	msgkeys "github.com/lsong98sh/chonkpilot-plugin-framework/runtime/topics"
)

// prjusrMarker 是 prjusr 层在插件键空间里的层级标记（`plugins.<id>.prjusr.<field>`）。
const prjusrMarker = "prjusr"

// pluginPrjUsrPrefix 返回调用方自身的 prjusr 键前缀。
func pluginPrjUsrPrefix(pluginID string) string {
	return pluginConfigPrefix(pluginID) + prjusrMarker + "."
}

// registerPrjUsrConfigCapabilities 注册 prjusr 配置读写能力（前缀强制 + 读侧收窄）。
func registerPrjUsrConfigCapabilities(reg *Registry, bus mq.Bus) {
	if bus == nil {
		return
	}
	reg.Register("plugin/v1/config.prjusr.get", func(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
		return handlePrjUsrConfigRead(ctx, bus, sess, args, false)
	})
	reg.Register("plugin/v1/config.prjusr.load", func(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
		return handlePrjUsrConfigRead(ctx, bus, sess, args, true)
	})
	reg.Register("plugin/v1/config.prjusr.set", func(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
		return handlePrjUsrConfigSet(ctx, bus, sess, args)
	})
	reg.Register("plugin/v1/config.prjusr.delete", func(ctx context.Context, sess *Session, args json.RawMessage) (any, error) {
		return handlePrjUsrConfigDelete(ctx, bus, sess, args)
	})
}

// handlePrjUsrConfigRead 读 prjusr 插件配置：
//
//   - 带键（`{id}` / `{key}`）→ `{data: <值串>}`（未配置 → 空串，与 project.get 同口径）；
//   - 不带键且 all=true（load）→ `{data: {<自身字段>: <值串>}}`（只回本插件 prjusr 键）；
//   - 不带键且 all=false（get）→ `config_key_missing`（与 project.get 一致需显式键）。
func handlePrjUsrConfigRead(ctx context.Context, bus mq.Bus, sess *Session, args json.RawMessage, all bool) (any, error) {
	pluginID, err := configCallerID(sess)
	if err != nil {
		return nil, err
	}
	_, view, err := configArgs(args)
	if err != nil {
		return nil, err
	}
	key := configKeyArg(view)
	if key == "" {
		if !all {
			return nil, errf(CodeArgsInvalid, "config: 缺少 id（prjusr 配置键）")
		}
		return listOwnPrjUsrConfig(ctx, bus, pluginID, view)
	}
	stored := pluginPrjUsrPrefix(pluginID) + key
	if err := validatePluginConfigKey(stored, pluginID); err != nil {
		return nil, err
	}
	payload := map[string]any{"id": stored}
	if inst, ok := view["instance_id"].(string); ok && strings.TrimSpace(inst) != "" {
		payload["instance_id"] = strings.TrimSpace(inst)
	}
	res, err := EmitData(ctx, bus, msgkeys.TopicDataPrjConfigLoad, payload)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	v, _ := resMap(res)["data"].(string)
	return map[string]any{"data": v}, nil
}

// listOwnPrjUsrConfig 读本插件的全部 prjusr 键（数据面 list 后按前缀收窄并剥前缀）。
func listOwnPrjUsrConfig(ctx context.Context, bus mq.Bus, pluginID string, view map[string]any) (any, error) {
	payload := map[string]any{}
	if inst, ok := view["instance_id"].(string); ok && strings.TrimSpace(inst) != "" {
		payload["instance_id"] = strings.TrimSpace(inst)
	}
	res, err := EmitData(ctx, bus, msgkeys.TopicDataPrjConfigList, payload)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	prefix := pluginPrjUsrPrefix(pluginID)
	out := map[string]any{}
	if list, ok := resMap(res)["list"].(map[string]any); ok {
		for k, v := range list {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			field := strings.TrimPrefix(k, prefix)
			if field == "" {
				continue
			}
			out[field] = v
		}
	}
	return map[string]any{"data": out}, nil
}

// handlePrjUsrConfigSet 写 prjusr 插件配置：`{entries:{<字段>:<值>}}`（或单键 `{id,value}`）。
// 先整批校验（前缀 / 键名 / 值类型与长度），任一失败即整批不写。
func handlePrjUsrConfigSet(ctx context.Context, bus mq.Bus, sess *Session, args json.RawMessage) (any, error) {
	pluginID, err := configCallerID(sess)
	if err != nil {
		return nil, err
	}
	_, view, err := configArgs(args)
	if err != nil {
		return nil, err
	}
	entries, err := configEntries(view)
	if err != nil {
		return nil, err
	}
	entriesOut := make(map[string]any, len(entries))
	for key, raw := range entries {
		stored := pluginPrjUsrPrefix(pluginID) + key
		if err := validatePluginConfigKey(stored, pluginID); err != nil {
			return nil, err
		}
		val, err := configScalar(stored, raw)
		if err != nil {
			return nil, err
		}
		entriesOut[stored] = val
	}
	// 数据面 save 的载荷形状固定为 `{data:{entries:{…}}}`（persist ConfigPayload，61 §3.1 不变）。
	body := map[string]any{"data": map[string]any{"entries": entriesOut}}
	if inst, ok := view["instance_id"].(string); ok && strings.TrimSpace(inst) != "" {
		body["instance_id"] = strings.TrimSpace(inst)
	}
	res, err := EmitData(ctx, bus, msgkeys.TopicDataPrjConfigSave, body)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	return res, nil
}

// handlePrjUsrConfigDelete 删一条 prjusr 插件配置（`{id}` / `{key}`；前缀同样强制）。
func handlePrjUsrConfigDelete(ctx context.Context, bus mq.Bus, sess *Session, args json.RawMessage) (any, error) {
	pluginID, err := configCallerID(sess)
	if err != nil {
		return nil, err
	}
	_, view, err := configArgs(args)
	if err != nil {
		return nil, err
	}
	key := configKeyArg(view)
	if key == "" {
		return nil, errf(CodeArgsInvalid, "config: 缺少 id（要删除的 prjusr 配置键）")
	}
	stored := pluginPrjUsrPrefix(pluginID) + key
	if err := validatePluginConfigKey(stored, pluginID); err != nil {
		return nil, err
	}
	body := map[string]any{"id": stored}
	if inst, ok := view["instance_id"].(string); ok && strings.TrimSpace(inst) != "" {
		body["instance_id"] = strings.TrimSpace(inst)
	}
	res, err := EmitData(ctx, bus, msgkeys.TopicDataPrjConfigDelete, body)
	if err != nil {
		return nil, &Error{Code: CodeInternal, Msg: err.Error()}
	}
	return res, nil
}

// resMap 把数据面应答（EmitData 已剥到 result）归一为 map。
func resMap(res any) map[string]any {
	if m, ok := res.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}
