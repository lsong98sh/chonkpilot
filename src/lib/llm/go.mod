module github.com/chonkpilot/chonkpilot-llm

go 1.26.0

require (
	github.com/chonkpilot/chonkpilot-assembly v0.0.0
	github.com/chonkpilot/chonkpilot-data v0.0.0
	github.com/chonkpilot/chonkpilot-mcp-server v0.0.0
	github.com/chonkpilot/chonkpilot-task v0.0.0
	github.com/modelcontextprotocol/go-sdk v1.7.0
	github.com/sgtdi/fswatcher v1.3.0
	golang.org/x/sys v0.47.0 // indirect
)

require (
	github.com/chonkpilot/chonkpilot-gwadapter v0.0.0 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/lsong98sh/chonkpilot-agent/types v0.0.0 // indirect
	github.com/rogpeppe/go-internal v1.14.1 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.etcd.io/bbolt v1.4.2 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/time v0.15.0 // indirect
	gopkg.in/check.v1 v1.0.0-20201130134442-10cb98267c6c // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/chonkpilot/chonkpilot-data => ../data

replace github.com/chonkpilot/chonkpilot-assembly => ../assembly

replace github.com/chonkpilot/chonkpilot-filesys => ../filesys

replace github.com/chonkpilot/chonkpilot-gwadapter => ../gwadapter

replace github.com/chonkpilot/chonkpilot-mcp-server => ../mcp-server

replace github.com/chonkpilot/chonkpilot-task => ../task

require github.com/lsong98sh/chonkpilot-plugin-framework v0.1.3

// TURNRUN-1 批次 2：契约类型仓 + 两个独立仓（本地克隆与主仓同级）——开发期本地 replace；
// 三仓发布新版本后删除本节。
// L6 动态池（2026-10-28）：gateway 内核同款本地 replace（发布新版本后删除该行）。

// 开发期依赖策略（2026-10-29）：同机跨仓依赖一律本地 replace；正式发版时统一切回版本号并删除本节。
replace (
	github.com/lsong98sh/chonkpilot-plugin-framework => ../../../../chonkpilot-framework/plugin/src
	// chonkpilot-util 为上述两仓的传递依赖（mqmatch / pathx / textx 等）：缺此 replace 时
	// 本模块的 `go vet` / `go test` 会因 go.sum 缺项而直接失败（构建单体的 src/desktop 已含同款 replace）。
	github.com/lsong98sh/chonkpilot-util => ../../../../chonkpilot-util
)

// TOPO-1（2026-10-29）：平台基座（core + 窗口层）已迁至 framework/host。
replace github.com/lsong98sh/chonkpilot-framework/host => ../../../../chonkpilot-framework/host/src

replace github.com/chonkpilot/chonkpilot-workspace => ../workspace

require (
	github.com/chonkpilot/chonkpilot-workspace v0.0.0-00010101000000-000000000000
	github.com/lsong98sh/chonkpilot-framework/host v0.0.0
	github.com/lsong98sh/chonkpilot-util v0.0.0
)

replace github.com/lsong98sh/chonkpilot-agent => ../../../../chonkpilot-agent

// M-P2.1：新运行时（agent/src）作为 data/agentstore 的依赖，开发期本地 replace。
replace github.com/lsong98sh/chonkpilot-agent/agent => ../../../../chonkpilot-agent/agent/src

replace github.com/lsong98sh/chonkpilot-agent/chat => ../../../../chonkpilot-agent/chat/src

replace github.com/lsong98sh/chonkpilot-agent/gateway => ../../../../chonkpilot-agent/gateway/src

replace github.com/lsong98sh/chonkpilot-agent/router => ../../../../chonkpilot-agent/router/src

replace github.com/lsong98sh/chonkpilot-agent/session => ../../../../chonkpilot-agent/session/src

replace github.com/lsong98sh/chonkpilot-agent/types => ../../../../chonkpilot-agent/types/src

require (
	github.com/lsong98sh/chonkpilot-agent/agent v0.0.0
	github.com/lsong98sh/chonkpilot-agent/chat v0.0.0
	github.com/lsong98sh/chonkpilot-agent/gateway v0.0.0-00010101000000-000000000000
	github.com/lsong98sh/chonkpilot-agent/router v0.0.0-00010101000000-000000000000
	github.com/lsong98sh/chonkpilot-agent/session v0.0.0-00010101000000-000000000000
)
