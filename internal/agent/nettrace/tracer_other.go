//go:build !linux && !darwin

package nettrace

import (
	"context"
	"net"
	"time"

	"hostmoon/pkg/protocol"
)

func probeCapabilitiesPlatform() (string, string) {
	return BackendUnsupported, BackendUnsupported
}

func runTracePlatform(ctx context.Context, reqID string, dstIP net.IP, port int, isV6 bool, maxHops, queries int, timeout time.Duration, backend string) protocol.TraceRouteResp {
	return protocol.TraceRouteResp{
		RequestID:  reqID,
		ResolvedIP: dstIP.String(),
		Protocol:   "tcp",
		Backend:    BackendUnsupported,
		Error:      "此节点当前平台不支持内置 TCP 路由追踪",
	}
}
