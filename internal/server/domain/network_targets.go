package domain

import (
	"errors"
	"fmt"
	"strings"

	"hostmoon/pkg/geo"
	"hostmoon/pkg/model"
)

func (s *Service) SaveNetProbeTarget(caller Caller, t *model.NetProbeTarget) error {
	if t == nil {
		return errors.New("target is required")
	}
	if t.SourceHostID == "" {
		return errors.New("source_host_id is required")
	}
	t.TargetHostID = strings.TrimSpace(t.TargetHostID)
	if t.RouteMode == model.RouteRelay && t.Protocol != model.ProbeTLS {
		return errors.New("relay route is only supported for tls protocol")
	}
	if t.RouteMode == model.RouteRelay && t.RelayHostID == "" {
		return errors.New("relay_host_id is required for relay route")
	}
	// AcceptRST 仅对 TCPing 协议有效，其余协议强制关闭避免脏字段残留
	if t.Protocol != model.ProbeTCP {
		t.AcceptRST = false
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, t.SourceHostID, t.TargetHostID, t.RelayHostID); err != nil {
		return err
	}

	switch t.Protocol {
	case model.ProbeTCP, model.ProbeTLS:
		if t.TargetHostID == "" && (t.TargetPort < 1 || t.TargetPort > 65535) {
			return fmt.Errorf("%w: 请填写有效的 TCP/TLS 目标端口（1–65535）", ErrBadRequest)
		}
	case model.ProbeICMP:
		t.TargetPort = 0
	default:
		return fmt.Errorf("%w: 仅支持 tcp、tls 或 icmp 探测", ErrBadRequest)
	}
	if t.TargetHostID == "" {
		t.AddressFamily = strings.ToLower(strings.TrimSpace(t.AddressFamily))
		if t.AddressFamily == "" {
			t.AddressFamily = "ipv4"
		}
		if t.AddressFamily != "ipv4" && t.AddressFamily != "ipv6" {
			return fmt.Errorf("%w: 探测协议族仅支持 ipv4 或 ipv6", ErrBadRequest)
		}
		addr, err := geo.NormalizeProbeAddress(t.TargetAddr, t.AddressFamily)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
		t.TargetAddr = addr
	}
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	t.FromChinaTemplate = false
	var oldSourceID string
	if t.ID != "" {
		var existing *model.NetProbeTarget
		if all, err := s.Meta.ListNetProbeTargets(""); err == nil {
			for i := range all {
				if all[i].ID == t.ID {
					existing = &all[i]
					oldSourceID = all[i].SourceHostID
					break
				}
			}
		}
		if oldSourceID != "" && oldSourceID != t.SourceHostID {
			if err := s.Authorize(caller, model.ScopeOpsStandard, oldSourceID); err != nil {
				return err
			}
		}
		// 编辑已有探测目标时，保留前端未显式修改的分类/调度/地理元字段
		if existing != nil {
			if t.Category == "" {
				t.Category = existing.Category
			}
			if t.Region == "" {
				t.Region = existing.Region
			}
			if t.IATA == "" {
				t.IATA = existing.IATA
			}
			if t.ISP == "" {
				t.ISP = existing.ISP
			}
			if t.SendIntervalSec <= 0 {
				t.SendIntervalSec = existing.SendIntervalSec
			}
			if t.ReportPeriodSec <= 0 {
				t.ReportPeriodSec = existing.ReportPeriodSec
			}
			if t.PacketsPerRound <= 0 {
				t.PacketsPerRound = existing.PacketsPerRound
			}
			if t.TimeoutMs <= 0 {
				t.TimeoutMs = existing.TimeoutMs
			}
			if t.RouteMode == "" {
				t.RouteMode = existing.RouteMode
			}
			if t.RelayHostID == "" && t.RouteMode == existing.RouteMode {
				t.RelayHostID = existing.RelayHostID
			}
			// 编辑频次、启停等参数仍由模板维护地址。手工更换端点后按自定义项保留。
			t.FromChinaTemplate = existing.FromChinaTemplate && t.SourceHostID == existing.SourceHostID &&
				t.TargetHostID == "" && t.TargetAddr == existing.TargetAddr && t.TargetPort == existing.TargetPort &&
				t.Protocol == existing.Protocol && t.AddressFamily == existing.AddressFamily &&
				t.Category == existing.Category && t.ISP == existing.ISP && t.IATA == existing.IATA
		}
	}
	if t.TargetHostID != "" {
		dst, err := s.Meta.GetHost(t.TargetHostID)
		if err != nil || dst == nil {
			return fmt.Errorf("%w: 未找到目标主机", ErrBadRequest)
		}
		if strings.TrimSpace(t.TargetAddr) == "" {
			t.TargetAddr = dst.Inbound.AdvertiseHost
		}
		t.TargetAddr = resolveHostAddrForFamily(dst, t.TargetAddr, t.AddressFamily)
		if t.RouteMode != model.RouteRelay {
			if t.TargetAddr == "" {
				return fmt.Errorf("%w: 目标主机缺少可用地址", ErrBadRequest)
			}
			if t.Protocol != model.ProbeICMP {
				if t.TargetPort == 0 {
					t.TargetPort = dst.Inbound.AdvertisePort
					if t.TargetPort == 0 {
						t.TargetPort = dst.Inbound.ListenPort
					}
				}
				if t.TargetPort < 1 || t.TargetPort > 65535 {
					return fmt.Errorf("%w: 目标主机缺少有效入站端口", ErrBadRequest)
				}
			}
		}
		if t.Region == "" {
			t.Region = dst.Region
		}
		if t.IATA == "" {
			t.IATA = dst.IATA
		}
	}
	if err := s.Meta.SaveNetProbeTarget(t); err != nil {
		return err
	}
	s.InvalidatePublicCache()
	s.invalidateHostBaselineCache(t.SourceHostID)
	s.pushHostConfigAsync(t.SourceHostID)
	if oldSourceID != "" && oldSourceID != t.SourceHostID {
		s.pushHostConfigAsync(oldSourceID)
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "netprobe.save", t.ID, "src="+t.SourceHostID+" proto="+string(t.Protocol), "ok")
	return nil
}

func (s *Service) DeleteNetProbeTarget(caller Caller, targetID string) error {
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	var oldSourceID string
	if all, err := s.Meta.ListNetProbeTargets(""); err == nil {
		for _, ex := range all {
			if ex.ID == targetID {
				oldSourceID = ex.SourceHostID
				break
			}
		}
	}
	if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, []string{oldSourceID}); err != nil {
		return err
	}
	if err := s.Meta.DeleteNetProbeTarget(targetID); err != nil {
		return err
	}
	s.InvalidatePublicCache()
	s.invalidateHostBaselineCache(oldSourceID)
	// P0-12：删除后推送原源主机配置，消除幽灵探测
	if oldSourceID != "" {
		s.pushHostConfigAsync(oldSourceID)
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "netprobe.delete", targetID, "src="+oldSourceID, "ok")
	return nil
}

// DeleteNetProbeTargetsBatch 批量删除探测目标：先全量原子校验所有目标源主机权限，
// 批量删除后仅刷新一次公开缓存并对每个受影响源主机合并推送一次配置，避免配置下发风暴。
func (s *Service) DeleteNetProbeTargetsBatch(caller Caller, targetIDs []string) (int, error) {
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	seen := make(map[string]struct{}, len(targetIDs))
	cleanIDs := make([]string, 0, len(targetIDs))
	for _, raw := range targetIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
	}
	if len(cleanIDs) == 0 {
		return 0, errors.New("ids are required")
	}

	all, err := s.Meta.ListNetProbeTargets("")
	if err != nil {
		return 0, err
	}
	byID := make(map[string]model.NetProbeTarget, len(all))
	for _, ex := range all {
		byID[ex.ID] = ex
	}

	sourceHostSet := make(map[string]struct{})
	sourceHostIDs := make([]string, 0)
	existingIDs := make([]string, 0, len(cleanIDs))
	for _, id := range cleanIDs {
		ex, ok := byID[id]
		if !ok {
			continue
		}
		existingIDs = append(existingIDs, id)
		if ex.SourceHostID != "" {
			if _, ok := sourceHostSet[ex.SourceHostID]; !ok {
				sourceHostSet[ex.SourceHostID] = struct{}{}
				sourceHostIDs = append(sourceHostIDs, ex.SourceHostID)
			}
		}
	}

	// 全量前置授权校验：若目标均不存在，仍校验调用方具备 OpsStandard 权限（受限主机令牌不可绕过）
	if len(existingIDs) == 0 {
		if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, nil); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if err := s.authorizeTargetHosts(caller, model.ScopeOpsStandard, sourceHostIDs); err != nil {
		return 0, err
	}

	deleted := 0
	changedHosts := make(map[string]struct{}, len(sourceHostSet))
	for _, id := range existingIDs {
		if err := s.Meta.DeleteNetProbeTarget(id); err != nil {
			return deleted, err
		}
		deleted++
		if srcID := byID[id].SourceHostID; srcID != "" {
			changedHosts[srcID] = struct{}{}
		}
	}
	if deleted > 0 {
		s.InvalidatePublicCache()
		for srcID := range changedHosts {
			s.invalidateHostBaselineCache(srcID)
			s.pushHostConfigAsync(srcID)
		}
		s.Meta.WriteAudit(
			caller.Actor,
			caller.SourceIP,
			"netprobe.batch_delete",
			"batch",
			fmt.Sprintf("count=%d hosts=%d", deleted, len(changedHosts)),
			"ok",
		)
	}
	return deleted, nil
}

// GetNetworkProbeSettings 读取平台级网络探测全局策略（默认关闭中国四网 ICMP 探测）。
func (s *Service) GetNetworkProbeSettings(caller Caller) (model.NetworkProbeSettings, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly); err != nil {
		return model.NetworkProbeSettings{}, err
	}
	cfg, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return model.NetworkProbeSettings{}, err
	}
	if s.AuthorizeGlobal(caller, model.ScopeAdminFull) != nil {
		cfg.ChinaISPTargets = nil
	} else if cfg.ChinaISPTargets == nil {
		cfg.ChinaISPTargets = []geo.ChinaISPTarget{}
	}
	if caller.IsHostScoped() && cfg.DefaultSourceHostID != "" &&
		s.Authorize(caller, model.ScopeReadOnly, cfg.DefaultSourceHostID) != nil {
		cfg.DefaultSourceHostID = ""
	}
	return cfg, err
}

// PatchNetworkProbeSettings 按非空指针字段部分更新平台级网络探测全局策略，
// 确保未传入的字段保留现有值（老库缺省 anomaly_premium_three_isp_only=true）。
func (s *Service) PatchNetworkProbeSettings(caller Caller, patch model.NetworkProbeSettingsPatch) (model.NetworkProbeSettings, int, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	prev, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}
	next := prev
	if patch.ChinaISPTargets != nil {
		next.ChinaISPTargets = *patch.ChinaISPTargets
	}
	if patch.ChinaISPICMPEnabled != nil {
		next.ChinaISPICMPEnabled = *patch.ChinaISPICMPEnabled
	}
	if patch.AnomalyPremiumThreeISPOnly != nil {
		next.AnomalyPremiumThreeISPOnly = *patch.AnomalyPremiumThreeISPOnly
	}
	if patch.AnomalySensitivity != nil {
		parsed, ok := model.ParseAnomalySensitivity(*patch.AnomalySensitivity)
		if !ok {
			return model.NetworkProbeSettings{}, 0, fmt.Errorf("%w: anomaly_sensitivity 仅支持 high / medium / low", ErrBadRequest)
		}
		next.AnomalySensitivity = parsed
	}
	if patch.DefaultSourceHostID != nil {
		next.DefaultSourceHostID = strings.TrimSpace(*patch.DefaultSourceHostID)
	}
	return s.saveNetworkProbeSettings(caller, prev, next)
}

// SaveNetworkProbeSettings 更新平台级网络探测策略。仅修改模板不会下发到节点。
// 当 china_isp_icmp_enabled 从关闭切换为开启时，自动为已配置中国四网模板的节点补齐缺失的 ICMP 目标（按节点能力）。
func (s *Service) SaveNetworkProbeSettings(caller Caller, cfg model.NetworkProbeSettings) (model.NetworkProbeSettings, int, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	prev, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}
	if cfg.ChinaISPTargets == nil {
		cfg.ChinaISPTargets = prev.ChinaISPTargets
	}
	return s.saveNetworkProbeSettings(caller, prev, cfg)
}

func (s *Service) saveNetworkProbeSettings(caller Caller, prev, cfg model.NetworkProbeSettings) (model.NetworkProbeSettings, int, error) {
	if cfg.ChinaISPTargets != nil {
		if _, err := geo.NormalizeChinaISPTargets(cfg.ChinaISPTargets); err != nil {
			return model.NetworkProbeSettings{}, 0, fmt.Errorf("%w: %v", ErrBadRequest, err)
		}
	}
	cfg.AnomalySensitivity = model.NormalizeAnomalySensitivity(cfg.AnomalySensitivity)
	cfg.DefaultSourceHostID = strings.TrimSpace(cfg.DefaultSourceHostID)
	if cfg.DefaultSourceHostID != "" {
		h, herr := s.Meta.GetHost(cfg.DefaultSourceHostID)
		if herr != nil || h.ID == "" || h.Status == model.HostStatusRetired || !h.Modules.NetProbe {
			return model.NetworkProbeSettings{}, 0, fmt.Errorf("%w: default_source_host_id 指向的主机不存在、已退役或未启用网络探测模块", ErrBadRequest)
		}
	}
	if err := s.Meta.SaveNetworkProbeSettings(cfg); err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}
	saved, err := s.GetNetworkProbeSettings(caller)
	if err != nil {
		return model.NetworkProbeSettings{}, 0, err
	}

	provisionedICMP := 0
	if saved.ChinaISPICMPEnabled && !prev.ChinaISPICMPEnabled && len(saved.ChinaISPTargets) > 0 {
		if allTargets, lerr := s.Meta.ListNetProbeTargets(""); lerr == nil {
			hostSeen := make(map[string]struct{})
			for _, t := range allTargets {
				if t.SourceHostID != "" && t.Category == "china_isp" && t.Protocol == model.ProbeTCP {
					hostSeen[t.SourceHostID] = struct{}{}
				}
			}
			for hid := range hostSeen {
				if added, _, _, serr := s.ensureChinaISPTargetsForHost(hid, saved, true); serr == nil {
					provisionedICMP += added
				}
			}
		}
	}

	s.InvalidatePublicCache()
	s.invalidateHealthCaches()
	if s.GW != nil && prev.ChinaISPICMPEnabled != saved.ChinaISPICMPEnabled {
		go s.GW.BroadcastConfigRefresh()
	}
	s.Meta.WriteAudit(
		caller.Actor,
		caller.SourceIP,
		"settings.network_probe.update",
		"platform",
		fmt.Sprintf("china_isp_targets=%d china_isp_icmp_enabled=%v anomaly_premium_three_isp_only=%v anomaly_sensitivity=%s default_source_host_id=%s provisioned_icmp=%d", len(saved.ChinaISPTargets), saved.ChinaISPICMPEnabled, saved.AnomalyPremiumThreeISPOnly, saved.AnomalySensitivity, saved.DefaultSourceHostID, provisionedICMP),
		"ok",
	)
	return saved, provisionedICMP, nil
}

// ensureChinaISPTargetsForHost 应用已配置的四网模板，或只为已配置的节点补齐 ICMP 目标。
func (s *Service) ensureChinaISPTargetsForHost(sourceHostID string, cfg model.NetworkProbeSettings, onlyAddICMP bool) (int, int, int, error) {
	srcHost, err := s.Meta.GetHost(sourceHostID)
	if err != nil {
		return 0, 0, 0, err
	}
	existing, err := s.Meta.ListNetProbeTargets(sourceHostID)
	if err != nil {
		return 0, 0, 0, err
	}
	add, update, remove := chinaTemplateChanges(srcHost, existing, cfg, onlyAddICMP)
	if err := s.Meta.ApplyChinaProbeChanges(sourceHostID, append(add, update...), remove); err != nil {
		return 0, 0, 0, err
	}
	return len(add), len(update), len(remove), nil
}

// ApplyChinaISPTemplate 为已有调用方保留新增数量。
func (s *Service) ApplyChinaISPTemplate(caller Caller, sourceHostID string) (int, error) {
	added, _, _, err := s.ApplyChinaISPTemplateChanges(caller, sourceHostID)
	return added, err
}

// ApplyChinaISPTemplateChanges 显式同步指定节点的模板目标，未保存过模板时禁止撤回已有目标。
func (s *Service) ApplyChinaISPTemplateChanges(caller Caller, sourceHostID string) (int, int, int, error) {
	sourceHostID = strings.TrimSpace(sourceHostID)
	if sourceHostID == "" {
		return 0, 0, 0, fmt.Errorf("%w: 请选择观测源节点", ErrBadRequest)
	}
	if err := s.Authorize(caller, model.ScopeOpsStandard, sourceHostID); err != nil {
		return 0, 0, 0, err
	}
	s.probeConfigMu.Lock()
	defer s.probeConfigMu.Unlock()
	cfg, err := s.Meta.GetNetworkProbeSettings()
	if err != nil {
		return 0, 0, 0, err
	}
	if !cfg.ChinaISPConfigured {
		return 0, 0, 0, fmt.Errorf("%w: 请先由管理员在网络探测页面配置并保存中国四网模板，再应用到节点", ErrBadRequest)
	}
	added, updated, removed, err := s.ensureChinaISPTargetsForHost(sourceHostID, cfg, false)
	if err != nil {
		return 0, 0, 0, err
	}
	if added+updated+removed != 0 {
		s.InvalidatePublicCache()
		s.invalidateHostBaselineCache(sourceHostID)
		s.pushHostConfigAsync(sourceHostID)
	}
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "netprobe.apply_china_isp", sourceHostID,
		fmt.Sprintf("added=%d updated=%d removed=%d icmp_enabled=%v", added, updated, removed, cfg.ChinaISPICMPEnabled), "ok")
	return added, updated, removed, nil
}
