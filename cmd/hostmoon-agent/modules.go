package main

import (
	"context"
	"net"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

// 各模块只声明自己的入口。按依赖顺序启动，停止时逆序释放资源。
// 接收到配置时持有 rt.mu，异步处理必须先核对所属会话和配置快照。
type agentModule struct {
	commands        map[string]func([]string)
	frames          map[protocol.MsgType]moduleFrame
	start           func(*agentRuntime, context.Context)
	stop            func(rt *agentRuntime, uninstall bool)
	describe        func(*agentRuntime, *model.HostCapabilities)
	reconcileLocked func(*agentRuntime, context.Context, *protocol.DesiredConfigMsg)
}

type moduleFrame func(*agentRuntime, context.Context, net.Conn, []byte)

// 只读注册表。构造时不启动后台任务，也不依赖运行中的会话。
var agentModules = []agentModule{
	// hm:if network
	networkModule(),
	// hm:end
	// hm:if webssh
	webSSHModule(),
	// hm:end
}

func (rt *agentRuntime) stopModules(uninstall bool) {
	for i := len(agentModules) - 1; i >= 0; i-- {
		if stop := agentModules[i].stop; stop != nil {
			stop(rt, uninstall)
		}
	}
}
