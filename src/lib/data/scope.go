// Scope 是 data 层的逻辑隔离维度：同一份 Table/Query API 既可用于分库
// （每个 dialog/user/project 一个物理库），也可用于合库（所有 scope 共用一个物理库，
// 查询统一注入 scope_key）。
//
// 约定（fail-closed）：SQL backend 的每一行都必须带 scope_key；跨 scope 读取必须显式
// 构造对应的 Scope，绝不允许空 scope 回退到「唯一实例」或「全部 scope」。
package data

import "fmt"

// Scope 描述一次数据访问所属的逻辑范围。
//
// Layer 必填（usr / prj / prjusr / dialog / plugin）；DialogID 非空表示对话正文域，
// PluginID 非空表示插件私有域；UserID/ProjectID 用于未来「单库多用户/多项目」布局。
type Scope struct {
	Layer     Layer
	UserID    string
	ProjectID string
	DialogID  string
	PluginID  string
}

// Key 返回写入 SQL 行的 scope_key。分库时它是常量，合库时它是隔离条件。
//
// 优先级：dialog > plugin > user/project > root。**Layer 不参与 key**：prj 与 prjusr
// 在 dataDir 临时形态下共用同一物理文件，必须共享同一 scope；分库时文件本身已隔离。
func (s Scope) Key() string {
	switch {
	case s.DialogID != "":
		return "dialog:" + s.DialogID
	case s.PluginID != "":
		return "plugin:" + s.PluginID
	case s.UserID != "" || s.ProjectID != "":
		return fmt.Sprintf("u:%s|p:%s", s.UserID, s.ProjectID)
	default:
		return "root"
	}
}
