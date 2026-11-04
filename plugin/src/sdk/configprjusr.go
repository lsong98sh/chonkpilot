package pluginsdk

import (
	"context"
	"encoding/json"
	"fmt"
)

// prjusr 层插件配置（G-82①）：本机本项目，跟随工作目录走；写入键由宿主强制加
// `plugins.<id>.prjusr.` 前缀（插件只传字段名）。读侧只回本插件自己的键。
//
// 与 `ConfigPrjUsr*` 并列的层级：usr（`plugin/v1/config.user.*`）、prj（`config.project.*`）。

// ConfigPrjUsrGet 读一项 prjusr 配置；未配置 → 空串。
func (p *Plugin) ConfigPrjUsrGet(ctx context.Context, key string) (string, error) {
	raw, err := p.Call(ctx, "plugin/v1/config.prjusr.get", map[string]any{"id": key})
	if err != nil {
		return "", err
	}
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Data, nil
}

// ConfigPrjUsrLoad 读本插件全部 prjusr 配置（字段名 → 值串）。
func (p *Plugin) ConfigPrjUsrLoad(ctx context.Context) (map[string]string, error) {
	raw, err := p.Call(ctx, "plugin/v1/config.prjusr.load", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.Data == nil {
		out.Data = map[string]string{}
	}
	return out.Data, nil
}

// ConfigPrjUsrSet 批量写 prjusr 配置（值为字符串 / 数字 / 布尔；任一键非法 → 整批不写）。
func (p *Plugin) ConfigPrjUsrSet(ctx context.Context, entries map[string]any) error {
	if len(entries) == 0 {
		return fmt.Errorf("pluginsdk: ConfigPrjUsrSet entries 不能为空")
	}
	_, err := p.Call(ctx, "plugin/v1/config.prjusr.set", map[string]any{"entries": entries})
	return err
}

// ConfigPrjUsrDelete 删一项 prjusr 配置（删除后回落到 prj / usr 继承）。
func (p *Plugin) ConfigPrjUsrDelete(ctx context.Context, key string) error {
	_, err := p.Call(ctx, "plugin/v1/config.prjusr.delete", map[string]any{"id": key})
	return err
}
