// store.go —— 插件权威存储端口（ConfigStore）。
//
// 框架不持有数据库实现：由宿主经 `Options.ConfigStore` 注入（例如 usr 层
// `chonkpilot.db` 的 bbolt 适配器）；未注入或打开失败 → 降级为纯文件态
// （`<DataDir>/plugins/<id>/config.json|secrets.json`）。
package mgr

// ConfigStore 是插件权威存储端口。
//
// table = 表/桶名（`plugin_config` / `plugin_secret` / `plugin_state`），id = 插件 id。
// Get 未命中返回 (nil, false, nil)；Delete 对不存在的行必须视为成功（幂等）。
//
// List 返回整表（key = 主键，value = 记录；实现可剔除存储层保留列）。用于
// `plugin_state` 的差量收敛（新增 / 更新 / 删除）。
type ConfigStore interface {
	Get(table, id string) (map[string]any, bool, error)
	List(table string) (map[string]map[string]any, error)
	Upsert(table, id string, values map[string]any) error
	Delete(table, id string) error
}

// ConfigStoreOpener 打开存储端口；release 可为 nil（无需关闭时）。
type ConfigStoreOpener func() (ConfigStore, func(), error)
