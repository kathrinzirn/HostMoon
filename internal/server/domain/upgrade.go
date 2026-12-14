package domain

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"hostmoon/modules"
	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

// AgentUpgradeResult 描述单台主机的免 SSH 在线升级结果。
type AgentUpgradeResult struct {
	HostID            string `json:"host_id"`
	HostName          string `json:"host_name"`
	Platform          string `json:"platform,omitempty"`
	PreviousVersion   string `json:"previous_version,omitempty"`
	TargetVersion     string `json:"target_version"`
	Method            string `json:"method"`                       // native_mtls | none
	Status            string `json:"status"`                       // upgraded | up_to_date | deferred | offline | skipped | failed
	Installed         bool   `json:"installed"`                    // 已收到二进制替换回执
	MigrationRequired bool   `json:"migration_required,omitempty"` // 需在原版本中先处理已部署的能力
	OnlineConfirmed   bool   `json:"online_confirmed"`             // 同一安装的新会话已报告目标版本
	Deferred          bool   `json:"deferred,omitempty"`
	Draining          bool   `json:"draining,omitempty"`
	ActiveSSH         int    `json:"active_ssh,omitempty"`
	ActiveRelays      int    `json:"active_relays,omitempty"`
	ActiveTransfers   int    `json:"active_transfers,omitempty"`
	Message           string `json:"message,omitempty"`
	Error             string `json:"error,omitempty"`
}

// FleetUpgradeReport 汇总全网在线节点免 SSH 滚动升级结果。
type FleetUpgradeReport struct {
	TargetVersion string               `json:"target_version"`
	Total         int                  `json:"total"`
	Upgraded      int                  `json:"upgraded"`
	UpToDate      int                  `json:"up_to_date"`
	Deferred      int                  `json:"deferred,omitempty"`
	Offline       int                  `json:"offline"`
	Failed        int                  `json:"failed"`
	Results       []AgentUpgradeResult `json:"results"`
}

// 旧节点仍按版本判断。同版本不同模块也需更新，是否可安全移除由当前 Agent 判定。
func (r *AgentUpgradeResult) needsUpgrade(current, target []string, force bool) bool {
	r.Method = "none"
	cmp, comparable := compareSemverVersion(r.PreviousVersion, r.TargetVersion)
	if !force && comparable && cmp > 0 {
		r.Status = "up_to_date"
		r.Message = fmt.Sprintf("当前版本 %s 已高于服务端版本 %s，无需降级", r.PreviousVersion, r.TargetVersion)
		return false
	}
	sameVersion := comparable && cmp == 0 || strings.TrimLeft(r.PreviousVersion, "vV") == strings.TrimLeft(r.TargetVersion, "vV")
	if !force && sameVersion && (len(current) == 0 || protocol.SameBuildModules(current, target)) {
		r.Status = "up_to_date"
		r.Message = fmt.Sprintf("已是最新版本 %s", r.TargetVersion)
		return false
	}
	return true
}

// UpgradeHostAgent 通过 HostMoon 自身 mTLS 通道完成单节点在线升级（零 SSH 依赖，天然穿透 NAT）：
// 通过原生 MsgUpgradeReq 协议（Ed25519 + ML-DSA-87 双签 + SHA256 + 新二进制自检 + 原子替换），兼容全部档位含 monitor-only。
func (s *Service) UpgradeHostAgent(ctx context.Context, caller Caller, hostID string, force bool) (*AgentUpgradeResult, error) {
	if err := model.SafeHostID(hostID); err != nil {
		return nil, err
	}
	if err := s.Authorize(caller, model.ScopeAdminFull, hostID); err != nil {
		return nil, err
	}
	h, err := s.Meta.GetHost(hostID)
	if err != nil {
		return nil, err
	}
	targetVer := strings.TrimSpace(s.Cfg.Version)
	if targetVer == "" {
		targetVer = "1.1.0"
	}
	res := &AgentUpgradeResult{
		HostID:          h.ID,
		HostName:        h.Name,
		PreviousVersion: strings.TrimSpace(h.Capabilities.AgentVersion),
		TargetVersion:   targetVer,
	}
	if h.Kind != model.HostKindAgent || h.Status == model.HostStatusRetired {
		res.Status = "skipped"
		res.Method = "none"
		res.Message = "非活跃 Agent 节点，已跳过"
		return res, nil
	}
	if s.GW == nil || h.ActiveInstallID == "" || !s.GW.IsOnline(h.ID) {
		res.Status = "offline"
		res.Method = "none"
		res.Error = "节点当前离线"
		return res, nil
	}
	goos := strings.ToLower(strings.TrimSpace(h.Capabilities.OS))
	goarch := strings.ToLower(strings.TrimSpace(h.Capabilities.Arch))
	if goos == "" || goarch == "" {
		res.Status = "failed"
		res.Method = "none"
		res.Error = "节点尚未上报系统平台信息 (os/arch)"
		return res, nil
	}
	res.Platform = goos + "/" + goarch

	targetModules := strings.Split(modules.Agent(), ",")
	currentModules := protocol.NormalizeBuildModules(h.Capabilities.BuildModules)
	if !res.needsUpgrade(currentModules, targetModules, force) {
		return res, nil
	}

	_, shaHex, sigB64, pqSigB64, err := s.resolveAgentBinarySigned(goos, goarch, true)
	if err != nil {
		res.Status = "failed"
		res.Method = "none"
		res.Error = err.Error()
		return res, nil
	}
	binName := fmt.Sprintf("hostmoon-agent-%s-%s", goos, goarch)
	baseURL := strings.TrimRight(strings.TrimSpace(s.Cfg.ControlPublicURL), "/")
	if baseURL == "" {
		res.Status = "failed"
		res.Method = "none"
		res.Error = "控制面未配置 ControlPublicURL"
		return res, nil
	}
	dlURL := fmt.Sprintf("%s/bootstrap/bin/%s", baseURL, binName)

	// 1. 优先尝试原生 mTLS 签名在线升级协议（MsgUpgradeReq，携带 CNSA 2.0 ML-DSA-87 双签）
	upCtx, cancel := context.WithTimeout(ctx, 140*time.Second)
	defer cancel()
	nativeResp, nativeErr := s.GW.SendAgentUpgradeForInstallation(upCtx, h.ID, h.ActiveInstallID, protocol.UpgradeReqMsg{
		TargetVersion:  targetVer,
		TargetModules:  targetModules,
		BinaryName:     binName,
		DownloadURL:    dlURL,
		SHA256Hex:      shaHex,
		SignatureB64:   sigB64,
		PQSignatureB64: pqSigB64,
		Force:          force,
	})
	res.MigrationRequired = nativeResp.MigrationRequired
	res.Installed = nativeResp.OK && !nativeResp.Deferred && !nativeResp.Draining
	if nativeErr == nil {
		res.Method = "native_mtls"
		res.Deferred = nativeResp.Deferred
		res.Draining = nativeResp.Draining
		res.ActiveSSH = nativeResp.ActiveSSH
		res.ActiveRelays = nativeResp.ActiveRelays
		res.ActiveTransfers = nativeResp.ActiveTransfers
		if nativeResp.Deferred || nativeResp.Draining {
			res.Status = "deferred"
			if nativeResp.PreviousVersion != "" {
				res.PreviousVersion = nativeResp.PreviousVersion
			}
			res.Message = nativeResp.Message
			if res.Message == "" {
				res.Message = fmt.Sprintf("节点存在活跃会话（SSH=%d, Relay=%d, Transfer=%d），升级已排空延后",
					nativeResp.ActiveSSH, nativeResp.ActiveRelays, nativeResp.ActiveTransfers)
			}
			s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "agent.upgrade", h.ID,
				fmt.Sprintf("method=native_mtls deferred=true ssh=%d relay=%d tx=%d", nativeResp.ActiveSSH, nativeResp.ActiveRelays, nativeResp.ActiveTransfers), "deferred")
			return res, nil
		}
		if nativeResp.OK {
			res.Status = "upgraded"
			res.OnlineConfirmed = true
			if nativeResp.PreviousVersion != "" {
				res.PreviousVersion = nativeResp.PreviousVersion
			}
			res.Message = fmt.Sprintf("Agent %s 已通过新会话重新上线", targetVer)
			s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "agent.upgrade", h.ID,
				fmt.Sprintf("method=native_mtls %s->%s", res.PreviousVersion, targetVer), "ok")
			return res, nil
		}
		res.Status = "failed"
		res.Error = nativeResp.Error
		if res.Error == "" {
			res.Error = "Agent 拒绝升级请求"
		}
		s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "agent.upgrade", h.ID, "method=native_mtls err="+res.Error, "failed")
		return res, nil
	}

	res.Method = "native_mtls"
	res.Status = "failed"
	res.Error = nativeErr.Error()
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "agent.upgrade", h.ID,
		fmt.Sprintf("method=native_mtls installed=%v online_confirmed=false err=%s", res.Installed, res.Error), "failed")
	return res, nil
}

// UpgradeAllOnlineAgents 并发限流滚动升级全网所有在线 Agent（零 SSH 依赖）。
func (s *Service) UpgradeAllOnlineAgents(ctx context.Context, caller Caller, force bool) (*FleetUpgradeReport, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return nil, err
	}
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	targetVer := strings.TrimSpace(s.Cfg.Version)
	if targetVer == "" {
		targetVer = "1.1.0"
	}
	var targets []model.Host
	for _, h := range hosts {
		if h.Kind == model.HostKindAgent && h.Status != model.HostStatusRetired {
			targets = append(targets, h)
		}
	}

	results := make([]AgentUpgradeResult, len(targets))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, h := range targets {
		wg.Add(1)
		go func(idx int, host model.Host) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := s.UpgradeHostAgent(ctx, caller, host.ID, force)
			if err != nil {
				results[idx] = AgentUpgradeResult{
					HostID:        host.ID,
					HostName:      host.Name,
					TargetVersion: targetVer,
					Status:        "failed",
					Error:         err.Error(),
				}
				return
			}
			results[idx] = *r
		}(i, h)
	}
	wg.Wait()

	rep := &FleetUpgradeReport{
		TargetVersion: targetVer,
		Total:         len(results),
		Results:       results,
	}
	for _, r := range results {
		switch r.Status {
		case "upgraded":
			rep.Upgraded++
		case "up_to_date":
			rep.UpToDate++
		case "deferred":
			rep.Deferred++
		case "offline":
			rep.Offline++
		case "failed":
			rep.Failed++
		}
	}
	return rep, nil
}

type parsedSemver struct {
	major int
	minor int
	patch int
	pre   []string
}

func parseSemverVersion(raw string) (parsedSemver, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "v"), "V"))
	if s == "" {
		return parsedSemver{}, false
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre []string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		preStr := s[idx+1:]
		s = s[:idx]
		if preStr != "" {
			pre = strings.Split(preStr, ".")
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemver{}, false
	}
	maj, err := strconv.Atoi(parts[0])
	if err != nil || maj < 0 {
		return parsedSemver{}, false
	}
	min, err := strconv.Atoi(parts[1])
	if err != nil || min < 0 {
		return parsedSemver{}, false
	}
	pat := 0
	if len(parts) == 3 {
		pat, err = strconv.Atoi(parts[2])
		if err != nil || pat < 0 {
			return parsedSemver{}, false
		}
	}
	return parsedSemver{major: maj, minor: min, patch: pat, pre: pre}, true
}

func compareSemverVersion(a, b string) (int, bool) {
	pa, okA := parseSemverVersion(a)
	pb, okB := parseSemverVersion(b)
	if !okA || !okB {
		return 0, false
	}
	if pa.major != pb.major {
		if pa.major < pb.major {
			return -1, true
		}
		return 1, true
	}
	if pa.minor != pb.minor {
		if pa.minor < pb.minor {
			return -1, true
		}
		return 1, true
	}
	if pa.patch != pb.patch {
		if pa.patch < pb.patch {
			return -1, true
		}
		return 1, true
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, true
	}
	if len(pa.pre) == 0 {
		return 1, true
	}
	if len(pb.pre) == 0 {
		return -1, true
	}
	n := len(pa.pre)
	if len(pb.pre) > n {
		n = len(pb.pre)
	}
	for i := 0; i < n; i++ {
		if i >= len(pa.pre) {
			return -1, true
		}
		if i >= len(pb.pre) {
			return 1, true
		}
		x, y := pa.pre[i], pb.pre[i]
		if x == y {
			continue
		}
		xn, xErr := strconv.Atoi(x)
		yn, yErr := strconv.Atoi(y)
		if xErr == nil && yErr == nil {
			if xn < yn {
				return -1, true
			}
			return 1, true
		}
		if xErr == nil {
			return -1, true
		}
		if yErr == nil {
			return 1, true
		}
		if x < y {
			return -1, true
		}
		return 1, true
	}
	return 0, true
}
