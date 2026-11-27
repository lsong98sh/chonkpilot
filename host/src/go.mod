module github.com/lsong98sh/chonkpilot-framework/host

go 1.26.0

require (
	github.com/gorilla/websocket v1.5.3
	github.com/jchv/go-webview2 v0.0.0
	github.com/lsong98sh/chonkpilot-plugin-framework v0.1.3
	github.com/lsong98sh/chonkpilot-util v0.0.0
	golang.org/x/sys v0.47.0
)

require (
	github.com/jchv/go-winloader v0.0.0-20250406163304-c1995be93bd1 // indirect
)

// 开发期依赖策略（2026-10-29）：同机跨仓依赖一律本地 replace；正式发版时统一切回版本号并删除本节。
replace (
	github.com/jchv/go-webview2 => ../../../chonkpilot-webview2
	github.com/lsong98sh/chonkpilot-plugin-framework => ../../plugin/src
	github.com/lsong98sh/chonkpilot-util => ../../../chonkpilot-util
)
