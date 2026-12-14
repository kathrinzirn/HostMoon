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

func probeDatagramBackend(method string, isV6 bool) string {
	return BackendUnsupported
}

func runDatagramTrace(ctx context.Context, resp protocol.TraceRouteResp, dstIP net.IP, port int, isV6 bool, maxHops, queries int, timeout time.Duration) protocol.TraceRouteResp {
	resp.Backend = BackendUnsupported
	resp.Error = "此节点当前平台不支持该协议的内置路由追踪"
	return resp
}
