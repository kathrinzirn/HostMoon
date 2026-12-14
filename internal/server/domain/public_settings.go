package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// PublicPortalPatch 按 JSON 字段是否出现区分保留、关闭和显式清空。
type PublicPortalPatch map[string]json.RawMessage

func (s *Service) GetPublicPortal(caller Caller) (model.PublicPortalConfig, error) {
	var pub model.PublicPortalConfig
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return pub, err
	}
	err := s.Meta.GetSetting("public_portal", &pub)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return pub, err
	}
	defaultNetworkAlerts(&pub)
	return pub, nil
}

func defaultNetworkAlerts(pub *model.PublicPortalConfig) {
	if pub.ShowNetworkAlerts == nil {
		v := model.NetworkEnabled()
		pub.ShowNetworkAlerts = &v
	}
}

func (p PublicPortalPatch) apply(pub *model.PublicPortalConfig) error {
	fields := map[string]any{
		"enabled":        &pub.Enabled,
		"site_title":     &pub.SiteTitle,
		"subtitle":       &pub.Subtitle,
		"announcement":   &pub.Announcement,
		"default_theme":  &pub.DefaultTheme,
		"show_nodes_tab": &pub.ShowNodesTab,
		// hm:if network
		"show_network_tab":              &pub.ShowNetworkTab,
		"show_compare_in_public":        &pub.ShowCompareInPublic,
		"show_mesh_in_public":           &pub.ShowMeshInPublic,
		"show_china_traces":             &pub.ShowChinaTraces,
		"show_global_traces":            &pub.ShowGlobalTraces,
		"show_network_alerts":           &pub.ShowNetworkAlerts,
		"public_china_source_host_ids":  &pub.PublicChinaSourceHostIDs,
		"public_global_source_host_ids": &pub.PublicGlobalSourceHostIDs,
		"global_mesh_only_selected":     &pub.GlobalMeshOnlySelected,
		// hm:end
	}
	changed := false
	for key, raw := range p {
		switch key {
		case "projection_version", "updated_at", "network_sources_split":
			// 兼容旧版完整快照。以上元数据由服务端维护。
			continue
		}
		dst, ok := fields[key]
		if !ok {
			return fmt.Errorf("%w: 未知的游客面板配置项", ErrBadRequest)
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, dst) != nil {
			return fmt.Errorf("%w: %s 的值无效", ErrBadRequest, key)
		}
		changed = true
	}
	if !changed {
		return fmt.Errorf("%w: 请提交需要修改的游客面板配置项", ErrBadRequest)
	}
	if _, ok := p["default_theme"]; ok && pub.DefaultTheme != "dark" && pub.DefaultTheme != "light" && pub.DefaultTheme != "" {
		return fmt.Errorf("%w: default_theme 仅支持 dark、light 或空字符串", ErrBadRequest)
	}
	// hm:if network
	if _, ok := p["public_china_source_host_ids"]; ok {
		pub.PublicChinaSourceHostIDs = dedupeHostIDs(pub.PublicChinaSourceHostIDs)
		pub.NetworkSourcesSplit = true
	}
	if _, ok := p["public_global_source_host_ids"]; ok {
		pub.PublicGlobalSourceHostIDs = dedupeHostIDs(pub.PublicGlobalSourceHostIDs)
		pub.NetworkSourcesSplit = true
	}
	defaultNetworkAlerts(pub)
	// hm:end
	return nil
}

func (s *Service) PatchPublicPortal(caller Caller, patch PublicPortalPatch) (model.PublicPortalConfig, error) {
	if err := s.AuthorizeGlobal(caller, model.ScopeAdminFull); err != nil {
		return model.PublicPortalConfig{}, err
	}
	// 历史无版本记录以 0 为基线。省略也只会匹配这类记录，不能绕过并发校验。
	var expected int64
	if raw, ok := patch["projection_version"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &expected) != nil || expected < 0 {
			return model.PublicPortalConfig{}, fmt.Errorf("%w: projection_version 需为非负整数", ErrBadRequest)
		}
	}
	pub, err := s.Meta.UpdatePublicPortal(expected, patch.apply)
	if err != nil {
		if errors.Is(err, storage.ErrPublicPortalConflict) {
			s.InvalidatePublicCache()
		}
		return model.PublicPortalConfig{}, err
	}
	s.InvalidatePublicCache()
	s.Meta.WriteAudit(caller.Actor, caller.SourceIP, "settings.public_portal", "public_portal",
		fmt.Sprintf("version=%d enabled=%v show_network_alerts=%v show_china_traces=%v show_global_traces=%v",
			pub.ProjectionVersion, pub.Enabled, pub.EffectiveShowNetworkAlerts(), pub.ShowChinaTraces, pub.ShowGlobalTraces), "ok")
	return pub, nil
}
