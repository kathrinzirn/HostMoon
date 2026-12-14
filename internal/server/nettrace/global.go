package nettrace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

// GlobalTraceCapabilityError 只检查源节点的配置和已上报能力，连接状态在实际下发前检查。
func GlobalTraceCapabilityError(host model.Host, family string) error {
	family = strings.ToLower(strings.TrimSpace(family))
	if err := GlobalProbeCapabilityError(host, family); err != nil {
		return err
	}
	return traceBackendError(host, family)
}

// GlobalProbeCapabilityError 验证网络模块和出站协议栈。出口回连只用 TLS，不要求支持逐跳探测。
func GlobalProbeCapabilityError(host model.Host, family string) error {
	if family != "ipv4" && family != "ipv6" {
		return errors.New("路由追踪地址族必须为 ipv4 或 ipv6")
	}
	if host.Kind != model.HostKindAgent || host.Status == model.HostStatusRetired {
		return errors.New("源节点不是可用的 Agent 节点")
	}
	if host.Profile == model.ProfileOpsLite || !host.Modules.NetProbe {
		return errors.New("源节点已禁用网络探测模块（net_probe）")
	}
	// 旧 Agent 未上报构建清单时，仍可依据分族后端判断是否可用。
	if modules := protocol.NormalizeBuildModules(host.Capabilities.BuildModules); len(modules) > 0 && !slices.Contains(modules, "network") {
		return errors.New("源节点 Agent 未编入网络探测模块（network）")
	}
	if hostMissingFamily(host, family) {
		return fmt.Errorf("源节点当前无 %s 网络", strings.ToUpper(family))
	}
	return nil
}

// TraceAgentOnline 根据网关当前的连接状态判断能否向源节点下发追踪请求。
func (m *Manager) TraceAgentOnline(hostID string) bool {
	return m != nil && m.exec != nil && m.exec.IsOnline(hostID)
}

// TraceGlobalDirection 只采集一个方向，目标由链路配置确定。四网分类、历史和告警均不参与。
func (m *Manager) TraceGlobalDirection(ctx context.Context, source model.Host, target string, port int, family string, cfg model.TraceScheduleConfig) model.GlobalTraceDirection {
	family = strings.ToLower(strings.TrimSpace(family))
	out := model.GlobalTraceDirection{Status: "unavailable", TargetAddr: strings.TrimSpace(target), TargetPort: port}
	if err := GlobalTraceCapabilityError(source, family); err != nil {
		out.Error = err.Error()
		return out
	}
	if out.TargetAddr == "" || port <= 0 || port > 65535 {
		out.Error = "目标节点缺少有效入站地址或 TCP 端口"
		return out
	}
	if !m.TraceAgentOnline(source.ID) {
		out.Error = "源节点 Agent 当前离线"
		return out
	}

	normalizeConfig(&cfg)
	resp, err := m.runTraceRPC(ctx, source.ID, "global", protocol.TraceRouteReq{
		Target: out.TargetAddr, Port: port, Family: family, MaxHops: cfg.MaxHops, Queries: cfg.Queries,
	})
	out.ResolvedIP = resp.ResolvedIP
	if err != nil {
		out.Status, out.Error = "failed", err.Error()
		switch {
		case ctx.Err() != nil:
			out.Error = ctx.Err().Error()
		case errors.Is(err, errTraceTransportAborted):
			out.Status, out.Error = "unavailable", "源节点 Agent 连接中断"
		case resp.Backend == "unsupported" || strings.HasPrefix(resp.Error, "net_probe module disabled"):
			// 本机策略或套接字权限可能已在能力上报后变更。
			out.Status = "unavailable"
		}
	}
	if len(resp.Hops) == 0 {
		return out
	}

	// 即使 Agent 在执行期间报错，仍保留它已返回的跳点，且不将其改判为成功。
	out.Hops = m.enrichedTraceHops(ctx, resp.Hops, cfg.Queries)
	out.HopCount = countUniqueTraceTTLs(out.Hops)
	responded := false
	for i := range out.Hops {
		h := &out.Hops[i]
		if h.Timeout || h.IP == "" {
			continue
		}
		responded = true
		h.ASN = normalizeASN(h.ASN)
		if h.ASN != "" && (len(out.ASNPath) == 0 || out.ASNPath[len(out.ASNPath)-1] != h.ASN) {
			out.ASNPath = append(out.ASNPath, h.ASN)
		}
	}
	if err == nil {
		switch {
		case resp.Reached: // Agent 仅凭 TCP 终点响应（含 RST）确认到达。
			out.Status = "reached"
			out.FinalRTTMs = roundTraceRTT(resp.FinalRTTMs)
		case responded:
			out.Status = "partial"
		default:
			out.Status = "timeout"
		}
	}
	return out
}
