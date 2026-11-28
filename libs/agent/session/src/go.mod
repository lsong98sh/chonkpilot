module github.com/lsong98sh/chonkpilot-agent/session

go 1.26.0

require (
	github.com/lsong98sh/chonkpilot-agent/types v0.0.0
	github.com/lsong98sh/chonkpilot-util v0.0.0
)

// 开发期依赖策略：同机跨仓依赖一律本地 replace；正式发版时统一切回版本号并删除本节。
replace github.com/lsong98sh/chonkpilot-agent/types => ../../types/src

replace github.com/lsong98sh/chonkpilot-util => ../../../chonkpilot-util
