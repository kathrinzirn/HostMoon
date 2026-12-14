package nettrace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

func traceBackendError(host model.Host, family string) error {
	v4 := strings.TrimSpace(host.Capabilities.TraceV4Backend)
	v6 := strings.TrimSpace(host.Capabilities.TraceV6Backend)
	if v4 == "" && v6 == "" {
		return ErrAgentTraceUpgradeRequired
	}
	backend := v4
	if family == "ipv6" {
		backend = v6
	}
	if backend == "" || backend == "unsupported" {
		return fmt.Errorf("此节点当前不支持 %s TCP 路由追踪", strings.ToUpper(family))
	}
	return nil
}

// runTraceRPC 统一下发 Agent TCP 追踪，调用方各自决定如何处理和保存失败结果。
func (m *Manager) runTraceRPC(ctx context.Context, hostID, label string, req protocol.TraceRouteReq) (protocol.TraceRouteResp, error) {
	if m.exec == nil {
		return protocol.TraceRouteResp{}, errors.New("控制面路由追踪网关未就绪")
	}
	// 低于 Linux 内核 1000ms 初始 SYN 重传 RTO，避免重传回包污染跳点 RTT。
	req.TimeoutMs = 900
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return protocol.TraceRouteResp{}, fmt.Errorf("%w: %v", errTraceTransportAborted, ctx.Err())
		}
		req.RequestID = fmt.Sprintf("nt_%s_%s_%d", label, req.Family, time.Now().UnixNano())
		attemptCtx, cancel := context.WithTimeout(ctx, traceRPCTimeout)
		resp, err := m.exec.RunTraceRoute(attemptCtx, hostID, req)
		cancel()

		// 取消时底层流可能只报告普通读写错误，不能当成目标追踪失败。
		if ctx.Err() != nil {
			return resp, fmt.Errorf("%w: %v", errTraceTransportAborted, ctx.Err())
		}
		if isTransientTransportErr(err) || (err == nil && isTransientTransportText(resp.Error)) {
			// Agent 升级或瞬断时等待稳定重连，仅重试一次。
			if attempt == 0 && m.waitHostOnline(ctx, hostID) {
				continue
			}
			if err == nil {
				err = errors.New(resp.Error)
			}
			return resp, fmt.Errorf("%w: %v", errTraceTransportAborted, err)
		}
		if err != nil {
			return resp, fmt.Errorf("路由追踪执行失败: %v", err)
		}
		if resp.Error != "" {
			return resp, errors.New(resp.Error)
		}
		if len(resp.Hops) == 0 {
			return resp, errors.New("未采集到有效路由跳点")
		}
		return resp, nil
	}
}

func (m *Manager) enrichedTraceHops(ctx context.Context, raw []protocol.TraceRawHop, queries int) []model.TraceHop {
	hops := convertRawTraceHops(raw, queries)
	enrichCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// 控制面统一批量 GeoIP + PTR 富化，并补全缺失的 BGP / IRR ASN。富化失败仍保留原始跳点。
	if m.geoV4 != nil {
		m.geoV4.EnrichHops(enrichCtx, m.getAPIV4Token(), hops)
	}
	if m.enricher != nil {
		m.enricher.EnrichHops(enrichCtx, hops)
	}
	return hops
}
