module github.com/lsong98sh/chonkpilot-agent/policies

go 1.26.0

require (
	github.com/lsong98sh/chonkpilot-agent/agent v0.0.0
	github.com/lsong98sh/chonkpilot-agent/chat v0.0.0
	github.com/lsong98sh/chonkpilot-agent/session v0.0.0
)

replace github.com/lsong98sh/chonkpilot-agent/agent => ../agent/src

replace github.com/lsong98sh/chonkpilot-agent/chat => ../chat/src

replace github.com/lsong98sh/chonkpilot-agent/session => ../session/src
