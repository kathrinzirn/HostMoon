package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash"
	"sort"
	"sync"
	"sync/atomic"

	"hostmoon/pkg/model"
)

type lazyEncodedPublicNet struct {
	once            sync.Once
	done            atomic.Bool
	payload         PublicEncodedPayload
	version         int
	generatedAtJSON []byte
	netDTO          model.PublicNetworkDTO
	backboneRaw     json.RawMessage
	prev            *PublicEncodedPayload
}

func (l *lazyEncodedPublicNet) get() PublicEncodedPayload {
	if l == nil {
		return PublicEncodedPayload{}
	}
	l.once.Do(func() {
		raw, err := marshalPublicSingleNetwork(l.version, l.generatedAtJSON, l.netDTO, l.backboneRaw)
		if err == nil {
			l.payload = encodePublicRawWithReuse(raw, l.prev)
		}
		l.prev = nil
		l.done.Store(true)
	})
	return l.payload
}

// NetworkPayload 按源 public_id 获取单源预编码/惰性编码载荷（复用单份预编码 backboneRaw）。
func (snap *PublicSnapshot) NetworkPayload(srcPubID string) (PublicEncodedPayload, bool) {
	if snap == nil {
		return PublicEncodedPayload{}, false
	}
	if le, ok := snap.lazyNetworksByPubID[srcPubID]; ok && le != nil {
		p := le.get()
		return p, len(p.Raw) > 0
	}
	p, ok := snap.NetworksByPubID[srcPubID]
	return p, ok && len(p.Raw) > 0
}

// marshalPublicSingleNetwork 复用已预编码的 top-level backboneRaw，避免对 24+ 个单源载荷重复反射序列化全量骨干拓扑。
func marshalPublicSingleNetwork(version int, generatedAtJSON []byte, netDTO model.PublicNetworkDTO, backboneRaw json.RawMessage) ([]byte, error) {
	if netDTO.Backbone != nil {
		return json.Marshal(map[string]any{
			"version":      version,
			"generated_at": json.RawMessage(generatedAtJSON),
			"network":      netDTO,
		})
	}
	netRaw, err := json.Marshal(netDTO)
	if err != nil {
		return nil, err
	}
	injectBB := netDTO.AllowGlobalNet && len(backboneRaw) > 0 && len(netRaw) >= 2 && netRaw[len(netRaw)-1] == '}'
	extra := 48 + len(generatedAtJSON) + len(netRaw)
	if injectBB {
		extra += len(backboneRaw) + 16
	}
	buf := bytes.NewBuffer(make([]byte, 0, extra))
	_, _ = fmt.Fprintf(buf, `{"version":%d,"generated_at":`, version)
	buf.Write(generatedAtJSON)
	buf.WriteString(`,"network":`)
	if injectBB {
		buf.Write(netRaw[:len(netRaw)-1])
		if len(netRaw) > 2 {
			buf.WriteByte(',')
		}
		buf.WriteString(`"backbone":`)
		buf.Write(backboneRaw)
		buf.WriteByte('}')
	} else {
		buf.Write(netRaw)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func selectDefaultPublicNetworkIndex(networks []model.PublicNetworkDTO) int {
	for i := range networks {
		if networks[i].HasChinaISP {
			return i
		}
	}
	return 0
}

func buildPublicOverviewProjection(proj *model.PublicProjectionV1, sources []model.PublicNetworkSourceMetaDTO, full bool) *model.PublicProjectionV1 {
	if proj == nil {
		return nil
	}
	view := &model.PublicProjectionV1{
		Version:        proj.Version,
		Config:         proj.Config,
		GeneratedAt:    proj.GeneratedAt,
		Hosts:          proj.Hosts,
		NetworkSources: sources,
		Backbone:       proj.Backbone,
	}
	if len(proj.Networks) == 0 {
		return view
	}
	var nets []model.PublicNetworkDTO
	if full {
		nets = make([]model.PublicNetworkDTO, len(proj.Networks))
		copy(nets, proj.Networks)
	} else {
		idx := selectDefaultPublicNetworkIndex(proj.Networks)
		nets = []model.PublicNetworkDTO{proj.Networks[idx]}
	}
	for i := range nets {
		nets[i].Backbone = nil
	}
	view.Networks = nets
	// 不再将 Network 与 Networks[0] 整份重复输出（节省 ~100KB）；源目录由 NetworkSources 提供
	view.Network = nil
	return view
}

func buildPublicNetworkPayloads(proj *model.PublicProjectionV1, prevSnap *PublicSnapshot) map[string]*lazyEncodedPublicNet {
	var backboneRaw json.RawMessage
	if proj.Backbone != nil {
		if b, err := json.Marshal(proj.Backbone); err == nil {
			backboneRaw = b
		}
	}
	generatedAtJSON, err := json.Marshal(proj.GeneratedAt)
	if err != nil {
		generatedAtJSON = []byte(`""`)
	}
	sources := make([]model.PublicNetworkSourceMetaDTO, 0, len(proj.Networks))
	lazyNets := make(map[string]*lazyEncodedPublicNet, len(proj.Networks))
	for _, netDTO := range proj.Networks {
		var alertCount int
		var worstState model.LinkHealthState
		if proj.Config.ShowNetworkAlerts {
			alertCount, worstState = summarizePublicSourceHealth(netDTO)
		}
		sources = append(sources, model.PublicNetworkSourceMetaDTO{
			SourcePublicID: netDTO.SourcePublicID,
			SourceAlias:    netDTO.SourceAlias,
			SourceIATA:     netDTO.SourceIATA,
			SourceRegion:   netDTO.SourceRegion,
			SourceLat:      netDTO.SourceLat,
			SourceLon:      netDTO.SourceLon,
			AllowChinaISP:  netDTO.AllowChinaISP,
			AllowGlobalNet: netDTO.AllowGlobalNet,
			HasChinaISP:    netDTO.HasChinaISP,
			HasGlobalNet:   netDTO.HasGlobalNet,
			TargetCount:    netDTO.TargetCount,
			AlertCount:     alertCount,
			WorstState:     worstState,
		})
		var prevNet *PublicEncodedPayload
		if prevSnap != nil {
			if ple, ok := prevSnap.lazyNetworksByPubID[netDTO.SourcePublicID]; ok && ple != nil && ple.done.Load() && len(ple.payload.Raw) > 0 {
				cp := ple.payload
				prevNet = &cp
			} else if p, ok := prevSnap.NetworksByPubID[netDTO.SourcePublicID]; ok && len(p.Raw) > 0 {
				cp := p
				prevNet = &cp
			}
		}
		entry := &lazyEncodedPublicNet{
			version:         proj.Version,
			generatedAtJSON: generatedAtJSON,
			netDTO:          netDTO,
			backboneRaw:     backboneRaw,
			prev:            prevNet,
		}
		lazyNets[netDTO.SourcePublicID] = entry
	}
	proj.NetworkSources = sources
	return lazyNets
}

func (s *Service) writePublicNetworkFingerprint(h hash.Hash, pl *publicRefreshPreload) {
	pubCfg := pl.pubCfg
	if pubCfg.ShowNetworkTab && pl.hostsLoaded {
		if pubCfg.ShowGlobalTraces && pubCfg.ShowMeshInPublic && len(pubCfg.PublicGlobalSourceHostIDs) > 0 {
			if cfg, err := s.Meta.GetGlobalTraceConfig(); err == nil {
				pl.globalTraces = cfg
				_, _ = fmt.Fprintf(h, "global-traces:%d,%d;", cfg.Revision, s.Meta.GlobalTraceGen())
			}
		}
		hostMap := make(map[string]model.Host, len(pl.hosts))
		for _, host := range pl.hosts {
			hostMap[host.ID] = host
		}
		orderedUnionIDs, chinaSet, _ := resolvePublicNetworkSourceSets(pubCfg)
		seenNet := make(map[string]struct{}, len(orderedUnionIDs))
		netIDs := make([]string, 0, len(orderedUnionIDs))
		for _, host := range publicNetworkSourceHosts(orderedUnionIDs, chinaSet, hostMap) {
			seenNet[host.ID] = struct{}{}
			netIDs = append(netIDs, host.ID)
		}
		// 若开启 ShowMeshInPublic，公开可见但未在观测源目录中的外部节点可能作为反向镜像源，一并纳入 HostNetWriteGen
		if pubCfg.ShowMeshInPublic {
			var extraIDs []string
			for _, host := range pl.hosts {
				if host.Public.Visible && isPublicSourceHostAllowed(host) {
					if _, dup := seenNet[host.ID]; !dup {
						seenNet[host.ID] = struct{}{}
						extraIDs = append(extraIDs, host.ID)
					}
				}
			}
			sort.Strings(extraIDs)
			netIDs = append(netIDs, extraIDs...)
		}
		for _, sid := range netIDs {
			_, _ = fmt.Fprintf(h, "w:%s=%d;", sid, s.Metrics.HostNetWriteGen(sid))
		}
	}
}
