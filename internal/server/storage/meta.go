package storage

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/crypto/argon2"

	"hostmoon/pkg/model"
)

// --- Settings & Auth ---

func (s *MetaStore) GetSettingRaw(key string) (string, error) {
	var gen uint64
	switch key {
	case "direct_ssh_settings", "public_portal":
		var loaded bool
		var raw string
		s.cacheMu.RLock()
		gen = s.settingsCacheGen
		switch key {
		case "direct_ssh_settings":
			loaded = s.directSSHSettingsLoaded
			raw = s.directSSHSettingsRaw
		case "public_portal":
			loaded = s.publicPortalLoaded
			raw = s.publicPortalRaw
		}
		s.cacheMu.RUnlock()
		if loaded {
			if raw == "" {
				return "", ErrNotFound
			}
			return raw, nil
		}
	}
	var val string
	err := s.ro().QueryRow(`SELECT value_json FROM settings WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		switch key {
		case "direct_ssh_settings":
			s.cacheMu.Lock()
			if s.settingsCacheGen == gen {
				s.directSSHSettingsLoaded = true
				s.directSSHSettingsRaw = ""
				s.directSSHSettingsCached = nil
			}
			s.cacheMu.Unlock()
		case "public_portal":
			s.cacheMu.Lock()
			if s.settingsCacheGen == gen {
				s.publicPortalLoaded = true
				s.publicPortalRaw = ""
				s.publicPortalCached = nil
			}
			s.cacheMu.Unlock()
		}
		return "", ErrNotFound
	}
	if err == nil {
		switch key {
		case "direct_ssh_settings":
			s.storeDirectSSHSettingsCache(val, gen)
		case "public_portal":
			s.storePublicPortalCache(val, gen)
		}
	}
	return val, err
}

func (s *MetaStore) GetSetting(key string, dst any) error {
	switch key {
	case "access_policy":
		if polPtr, ok := dst.(*model.AccessPolicy); ok && polPtr != nil {
			cp, err := s.GetAccessPolicyCached()
			if err != nil {
				return err
			}
			*polPtr = cloneAccessPolicy(cp.Policy)
			return nil
		}
	case "direct_ssh_settings":
		if cfgPtr, ok := dst.(*model.DirectSSHSettings); ok && cfgPtr != nil {
			cfg, err := s.getDirectSSHSettingsCached()
			if err != nil {
				return err
			}
			*cfgPtr = cfg
			return nil
		}
	case "public_portal":
		if pubPtr, ok := dst.(*model.PublicPortalConfig); ok && pubPtr != nil {
			pub, err := s.getPublicPortalCached()
			if err != nil {
				return err
			}
			*pubPtr = publicPortalForBuild(pub)
			return nil
		}
	}
	raw, err := s.GetSettingRaw(key)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}

func (s *MetaStore) SetSetting(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO settings(key, value_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		key, string(b), s.nowRFC3339())
	if err == nil {
		s.invalidateSettingCache(key)
	}
	return err
}

func (s *MetaStore) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	if err == nil {
		s.invalidateSettingCache(key)
	}
	return err
}

func (s *MetaStore) invalidateSettingCache(key string) {
	switch key {
	case "direct_ssh_settings":
		s.cacheMu.Lock()
		s.settingsCacheGen++
		s.directSSHSettingsLoaded = false
		s.directSSHSettingsRaw = ""
		s.directSSHSettingsCached = nil
		s.cacheMu.Unlock()
	case "public_portal":
		s.cacheMu.Lock()
		s.settingsCacheGen++
		s.publicPortalLoaded = false
		s.publicPortalRaw = ""
		s.publicPortalCached = nil
		s.cacheMu.Unlock()
	// hm:if network
	case "network_probe_settings":
		s.cacheMu.Lock()
		s.settingsCacheGen++
		s.netProbeSettingsLoaded = false
		s.cacheMu.Unlock()
		// hm:end
	}
}

func cloneBoolPtr(in *bool) *bool {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func cloneDirectSSHSettings(in model.DirectSSHSettings) model.DirectSSHSettings {
	in.LaunchNativeTerminal = cloneBoolPtr(in.LaunchNativeTerminal)
	// hm:if webssh
	in.WebSSHEnabled = cloneBoolPtr(in.WebSSHEnabled)
	// hm:end
	return in
}

func clonePublicPortalConfig(in model.PublicPortalConfig) model.PublicPortalConfig {
	in.ShowNetworkAlerts = cloneBoolPtr(in.ShowNetworkAlerts)
	in.PublicChinaSourceHostIDs = cloneStringSlice(in.PublicChinaSourceHostIDs)
	in.PublicGlobalSourceHostIDs = cloneStringSlice(in.PublicGlobalSourceHostIDs)
	return in
}

func (s *MetaStore) storeDirectSSHSettingsCache(raw string, gen uint64) *model.DirectSSHSettings {
	var cfg model.DirectSSHSettings
	var parsed *model.DirectSSHSettings
	if json.Unmarshal([]byte(raw), &cfg) == nil {
		cp := cloneDirectSSHSettings(cfg)
		parsed = &cp
	}
	s.cacheMu.Lock()
	if s.settingsCacheGen == gen {
		s.directSSHSettingsLoaded = true
		s.directSSHSettingsRaw = raw
		s.directSSHSettingsCached = parsed
	}
	s.cacheMu.Unlock()
	return parsed
}

func (s *MetaStore) getDirectSSHSettingsCached() (model.DirectSSHSettings, error) {
	s.cacheMu.RLock()
	gen := s.settingsCacheGen
	loaded := s.directSSHSettingsLoaded
	raw := s.directSSHSettingsRaw
	cached := s.directSSHSettingsCached
	s.cacheMu.RUnlock()
	if loaded {
		if raw == "" {
			return model.DirectSSHSettings{}, ErrNotFound
		}
		if cached != nil {
			return cloneDirectSSHSettings(*cached), nil
		}
		var cfg model.DirectSSHSettings
		return cfg, json.Unmarshal([]byte(raw), &cfg)
	}
	var val string
	err := s.ro().QueryRow(`SELECT value_json FROM settings WHERE key = 'direct_ssh_settings'`).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		s.cacheMu.Lock()
		if s.settingsCacheGen == gen {
			s.directSSHSettingsLoaded = true
			s.directSSHSettingsRaw = ""
			s.directSSHSettingsCached = nil
		}
		s.cacheMu.Unlock()
		return model.DirectSSHSettings{}, ErrNotFound
	}
	if err != nil {
		return model.DirectSSHSettings{}, err
	}
	parsed := s.storeDirectSSHSettingsCache(val, gen)
	if parsed == nil {
		var cfg model.DirectSSHSettings
		return cfg, json.Unmarshal([]byte(val), &cfg)
	}
	return cloneDirectSSHSettings(*parsed), nil
}

func (s *MetaStore) storePublicPortalCache(raw string, gen uint64) *model.PublicPortalConfig {
	var pub model.PublicPortalConfig
	var parsed *model.PublicPortalConfig
	if json.Unmarshal([]byte(raw), &pub) == nil {
		cp := clonePublicPortalConfig(pub)
		parsed = &cp
	}
	s.cacheMu.Lock()
	if s.settingsCacheGen == gen {
		s.publicPortalLoaded = true
		s.publicPortalRaw = raw
		s.publicPortalCached = parsed
	}
	s.cacheMu.Unlock()
	return parsed
}

func (s *MetaStore) getPublicPortalCached() (model.PublicPortalConfig, error) {
	s.cacheMu.RLock()
	gen := s.settingsCacheGen
	loaded := s.publicPortalLoaded
	raw := s.publicPortalRaw
	cached := s.publicPortalCached
	s.cacheMu.RUnlock()
	if loaded {
		if raw == "" {
			return model.PublicPortalConfig{}, ErrNotFound
		}
		if cached != nil {
			return clonePublicPortalConfig(*cached), nil
		}
		var pub model.PublicPortalConfig
		return pub, json.Unmarshal([]byte(raw), &pub)
	}
	var val string
	err := s.ro().QueryRow(`SELECT value_json FROM settings WHERE key = 'public_portal'`).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		s.cacheMu.Lock()
		if s.settingsCacheGen == gen {
			s.publicPortalLoaded = true
			s.publicPortalRaw = ""
			s.publicPortalCached = nil
		}
		s.cacheMu.Unlock()
		return model.PublicPortalConfig{}, ErrNotFound
	}
	if err != nil {
		return model.PublicPortalConfig{}, err
	}
	parsed := s.storePublicPortalCache(val, gen)
	if parsed == nil {
		var pub model.PublicPortalConfig
		return pub, json.Unmarshal([]byte(val), &pub)
	}
	return clonePublicPortalConfig(*parsed), nil
}

// CompileAccessPolicy 为保存前预检和实际准入生成同一份不可变规则。
func CompileAccessPolicy(pol model.AccessPolicy) *ImmutableAccessPolicy {
	return &ImmutableAccessPolicy{
		Policy:               cloneAccessPolicy(pol),
		LANPrefixes:          parsePrefixList(pol.LANAllowCIDRs),
		AdminAllowPrefixes:   parsePrefixList(pol.AdminAllowCIDRs),
		MCPAllowPrefixes:     parsePrefixList(pol.MCPAllowCIDRs),
		TrustedProxyPrefixes: parsePrefixList(pol.TrustedProxies),
	}
}

// 访问策略还可由独立的恢复进程修改。每次准入以 WAL 的已提交行作为版本，
// 只复用相同原文的只读解析结果，读库出错时不能继续使用旧授权。
func (s *MetaStore) currentAccessPolicy() (*accessPolicySnapshot, error) {
	raw, err := s.GetSettingRaw("access_policy")
	if err != nil {
		return nil, err
	}
	if cp := s.accessPolicy.Load(); cp != nil && cp.raw == raw {
		return cp, nil
	}
	pol, err := decodeAccessPolicy(raw)
	if err != nil {
		return nil, err
	}
	cp := &accessPolicySnapshot{
		raw: raw,
		cached: CachedAccessPolicy{
			Policy:         pol,
			TrustedProxies: parseCIDRList(pol.TrustedProxies),
			LANAllow:       parseCIDRList(pol.LANAllowCIDRs),
			AdminAllow:     parseCIDRList(pol.AdminAllowCIDRs),
			MCPAllow:       parseCIDRList(pol.MCPAllowCIDRs),
		},
		immutable: CompileAccessPolicy(pol),
	}
	s.accessPolicy.Store(cp)
	return cp, nil
}

type accessPolicySnapshot struct {
	raw       string
	cached    CachedAccessPolicy
	immutable *ImmutableAccessPolicy
}

// GetAccessPolicyImmutable 的返回值在本次请求内不可变。
func (s *MetaStore) GetAccessPolicyImmutable() (*ImmutableAccessPolicy, error) {
	cp, err := s.currentAccessPolicy()
	if err != nil {
		return nil, err
	}
	return cp.immutable, nil
}

func (s *MetaStore) GetAccessPolicyCached() (*CachedAccessPolicy, error) {
	cp, err := s.currentAccessPolicy()
	if err != nil {
		return nil, err
	}
	return cloneCachedAccessPolicy(&cp.cached), nil
}

func parsePrefixList(entries []string) []netip.Prefix {
	if len(entries) == 0 {
		return nil
	}
	out := make([]netip.Prefix, 0, len(entries))
	for _, raw := range entries {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			if p, err := netip.ParsePrefix(item); err == nil {
				if p.Addr().Is4In6() && p.Bits() >= 96 {
					p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
				}
				out = append(out, p.Masked())
			}
			continue
		}
		if addr, err := netip.ParseAddr(item); err == nil {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return out
}

func cloneStringSlice(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneIPNetSlice(in []*net.IPNet) []*net.IPNet {
	if in == nil {
		return nil
	}
	out := make([]*net.IPNet, len(in))
	for i, n := range in {
		if n == nil {
			continue
		}
		ipCopy := make(net.IP, len(n.IP))
		copy(ipCopy, n.IP)
		maskCopy := make(net.IPMask, len(n.Mask))
		copy(maskCopy, n.Mask)
		out[i] = &net.IPNet{IP: ipCopy, Mask: maskCopy}
	}
	return out
}

func cloneAccessPolicy(p model.AccessPolicy) model.AccessPolicy {
	p.TrustedProxies = cloneStringSlice(p.TrustedProxies)
	p.LANAllowCIDRs = cloneStringSlice(p.LANAllowCIDRs)
	p.AdminAllowCIDRs = cloneStringSlice(p.AdminAllowCIDRs)
	p.MCPAllowCIDRs = cloneStringSlice(p.MCPAllowCIDRs)
	return p
}

func cloneCachedAccessPolicy(c *CachedAccessPolicy) *CachedAccessPolicy {
	if c == nil {
		return nil
	}
	return &CachedAccessPolicy{
		Policy:         cloneAccessPolicy(c.Policy),
		TrustedProxies: cloneIPNetSlice(c.TrustedProxies),
		LANAllow:       cloneIPNetSlice(c.LANAllow),
		AdminAllow:     cloneIPNetSlice(c.AdminAllow),
		MCPAllow:       cloneIPNetSlice(c.MCPAllow),
	}
}

func parseCIDRList(entries []string) []*net.IPNet {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*net.IPNet, 0, len(entries))
	for _, raw := range entries {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			if _, ipNet, err := net.ParseCIDR(item); err == nil && ipNet != nil {
				out = append(out, ipNet)
			}
			continue
		}
		ip := net.ParseIP(item)
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			out = append(out, &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)})
		} else {
			out = append(out, &net.IPNet{IP: ip.To16(), Mask: net.CIDRMask(128, 128)})
		}
	}
	return out
}

// SetSealedSetting 使用 Vault (AES-256-GCM) 加密敏感字符串并持久化到 settings 表；空串会删除对应键。
func (s *MetaStore) SetSealedSetting(key, plaintext string) error {
	trimmed := strings.TrimSpace(plaintext)
	if trimmed == "" {
		return s.DeleteSetting(key)
	}
	if s.vault == nil {
		return errors.New("vault not initialized")
	}
	sealed, err := s.vault.SealString("setting:"+key, trimmed)
	if err != nil {
		return err
	}
	return s.SetSetting(key, map[string]string{"sealed": sealed})
}

// GetSealedSetting 读取并解密经 SetSealedSetting 加密保存的敏感字符串；不存在时返回 ("", ErrNotFound)。
func (s *MetaStore) GetSealedSetting(key string) (string, error) {
	var box struct {
		Sealed string `json:"sealed"`
	}
	if err := s.GetSetting(key, &box); err != nil {
		return "", err
	}
	if strings.TrimSpace(box.Sealed) == "" {
		return "", ErrNotFound
	}
	if s.vault == nil {
		return "", errors.New("vault not initialized")
	}
	return s.vault.OpenString("setting:"+key, box.Sealed)
}

type adminCredential struct {
	Username         string `json:"username"`
	SaltHex          string `json:"salt_hex,omitempty"`
	HashHex          string `json:"hash_hex,omitempty"`
	PasswordDisabled bool   `json:"password_disabled,omitempty"`
}

// PasskeyRecord 存储管理员已绑定的标准 WebAuthn / Passkey 凭据。
type PasskeyRecord struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	CredIDB64  string          `json:"cred_id_b64"`
	CredJSON   json.RawMessage `json:"cred_json"`
	CreatedAt  time.Time       `json:"created_at"`
	LastUsedAt *time.Time      `json:"last_used_at,omitempty"`
}

func (s *MetaStore) IsPasswordEnabled() bool {
	var cred adminCredential
	if err := s.GetSetting("admin_auth", &cred); err != nil {
		return false
	}
	return !cred.PasswordDisabled && cred.HashHex != ""
}

// DisableAdminPassword 在确认至少已绑定一个 Passkey 后，删除密码哈希并关闭密码登录（与 DeletePasskey 互斥，防止并发锁死）。
func (s *MetaStore) DisableAdminPassword(dataDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	pks, err := s.ListPasskeys()
	if err != nil {
		return err
	}
	if len(pks) == 0 {
		return errors.New("at least one passkey must be registered before disabling password login")
	}
	var cred adminCredential
	_ = s.GetSetting("admin_auth", &cred)
	if cred.Username == "" {
		cred.Username = "admin"
	}
	cred.SaltHex = ""
	cred.HashHex = ""
	cred.PasswordDisabled = true
	if err := s.SetSetting("admin_auth", cred); err != nil {
		return err
	}
	if dataDir != "" {
		_ = os.Remove(filepath.Join(dataDir, "bootstrap-admin.txt"))
	}
	return nil
}

func newAdminCredential(username, plain string) (adminCredential, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return adminCredential{}, err
	}
	hash := argon2.IDKey([]byte(plain), salt, 2, 32*1024, 1, 32)
	return adminCredential{Username: username, SaltHex: hex.EncodeToString(salt), HashHex: hex.EncodeToString(hash)}, nil
}

func (s *MetaStore) SetAdminPassword(username, plain string) error {
	cred, err := newAdminCredential(username, plain)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.SetSetting("admin_auth", cred)
}

func (s *MetaStore) VerifyAdminPassword(username, plain string) bool {
	var cred adminCredential
	if err := s.GetSetting("admin_auth", &cred); err != nil {
		return false
	}
	if cred.PasswordDisabled || cred.HashHex == "" || cred.SaltHex == "" {
		return false
	}
	if cred.Username != username {
		return false
	}
	salt, err := hex.DecodeString(cred.SaltHex)
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(cred.HashHex)
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(plain), salt, 2, 32*1024, 1, 32)
	if len(got) != len(want) {
		return false
	}
	var diff byte
	for i := range got {
		diff |= got[i] ^ want[i]
	}
	return diff == 0
}

// GetOrCreateAdminWebAuthnUID 返回管理员稳定的 32 字节 WebAuthn UserHandle（并发互斥初始化）。
func (s *MetaStore) GetOrCreateAdminWebAuthnUID() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var uidHex string
	if err := s.GetSetting("admin_webauthn_uid", &uidHex); err == nil && len(uidHex) >= 32 {
		if b, err2 := hex.DecodeString(uidHex); err2 == nil && len(b) > 0 {
			return b, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	if err := s.SetSetting("admin_webauthn_uid", hex.EncodeToString(raw)); err != nil {
		return nil, err
	}
	return raw, nil
}

func (s *MetaStore) ListPasskeys() ([]PasskeyRecord, error) {
	var list []PasskeyRecord
	if err := s.GetSetting("admin_passkeys", &list); err != nil {
		if errors.Is(err, ErrNotFound) {
			return []PasskeyRecord{}, nil
		}
		return nil, err
	}
	if list == nil {
		return []PasskeyRecord{}, nil
	}
	return list, nil
}

func (s *MetaStore) SavePasskey(rec PasskeyRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.ListPasskeys()
	if err != nil {
		return err
	}
	updated := false
	for i := range list {
		if list[i].ID == rec.ID || (rec.CredIDB64 != "" && list[i].CredIDB64 == rec.CredIDB64) {
			list[i] = rec
			updated = true
			break
		}
	}
	if !updated {
		list = append(list, rec)
	}
	return s.SetSetting("admin_passkeys", list)
}

// ErrPasskeySignCountConflict 表示并发登录或重新认证断言的 SignCount 落后于当前已提交值，疑似重放或克隆认证器（G8）。
var ErrPasskeySignCountConflict = errors.New("passkey sign count conflict")

// extractPasskeySignCount 使用项目锁定的真实 go-webauthn 结构体解析持久化凭据的 SignCount（signCount 驼峰字段，G8）。
func extractPasskeySignCount(raw []byte) uint32 {
	if len(raw) == 0 {
		return 0
	}
	var cred webauthn.Credential
	if err := json.Unmarshal(raw, &cred); err == nil {
		return cred.Authenticator.SignCount
	}
	return 0
}

// applyPasskeyUpdateTx 在已有事务与互斥锁内统一校验凭据未撤销、校验 SignCount 严格递增（保留 0->0 语义）并回写凭据。
// 普通登录与 Passkey 重新认证共用此唯一推进逻辑（G8）。
func (s *MetaStore) applyPasskeyUpdateTx(
	tx *sql.Tx,
	credIDB64 string,
	newSignCount uint32,
	credJSON []byte,
	usedAt time.Time,
) (string, error) {
	var rawList string
	if err := tx.QueryRow(`SELECT value_json FROM settings WHERE key = 'admin_passkeys'`).Scan(&rawList); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	var list []PasskeyRecord
	if err := json.Unmarshal([]byte(rawList), &list); err != nil {
		return "", err
	}

	idx := -1
	for i := range list {
		if list[i].CredIDB64 == credIDB64 {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", ErrNotFound
	}

	oldSC := extractPasskeySignCount(list[idx].CredJSON)
	// 仅在不支持计数器的认证器（0 -> 0）放行；一旦存在非零计数，必须严格递增，杜绝并发覆盖或倒退
	if (oldSC > 0 || newSignCount > 0) && newSignCount <= oldSC {
		return "", ErrPasskeySignCountConflict
	}

	if len(credJSON) > 0 {
		list[idx].CredJSON = credJSON
	}
	ts := usedAt.UTC()
	list[idx].LastUsedAt = &ts
	credName := list[idx].Name

	updatedJSON, err := json.Marshal(list)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO settings(key, value_json, updated_at) VALUES ('admin_passkeys', ?, ?)
		ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json, updated_at=excluded.updated_at`,
		string(updatedJSON), s.nowRFC3339()); err != nil {
		return "", err
	}
	return credName, nil
}

// CompletePasskeyLogin 在互斥锁与单一 SQLite 事务内原子完成：
// 1. 核验目标 Passkey 尚未被撤销；
// 2. 用真实 webauthn.Credential 校验新 SignCount 不倒退（防并发断言互相覆盖）；
// 3. 回写凭据与最后使用时间，并在同一事务中签发 Web 会话（消除撤销与建会话间的竞态，G8）。
func (s *MetaStore) CompletePasskeyLogin(
	credIDB64 string,
	newSignCount uint32,
	credJSON []byte,
	usedAt time.Time,
	username string,
	ttl time.Duration,
) (credName string, token string, exp time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return "", "", time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()

	credName, err = s.applyPasskeyUpdateTx(tx, credIDB64, newSignCount, credJSON, usedAt)
	if err != nil {
		return "", "", time.Time{}, err
	}

	rawTok := make([]byte, 32)
	if _, err := rand.Read(rawTok); err != nil {
		return "", "", time.Time{}, err
	}
	token = hex.EncodeToString(rawTok)
	exp = s.nowUTC().Add(ttl)
	if _, err := tx.Exec(`INSERT INTO web_sessions(session_hash, username, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		SHA256Hex(token), username, exp.Format(time.RFC3339), s.nowRFC3339()); err != nil {
		return "", "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", "", time.Time{}, err
	}
	return credName, token, exp, nil
}

// UpdatePasskeyAfterLogin 在事务内统一校验凭据未撤销与 SignCount 严格递增后回写（供 Passkey 重新认证共用，G8）。
func (s *MetaStore) UpdatePasskeyAfterLogin(credIDB64 string, newSignCount uint32, credJSON []byte, usedAt time.Time) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()

	name, err := s.applyPasskeyUpdateTx(tx, credIDB64, newSignCount, credJSON, usedAt)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", false, nil
		}
		return "", true, err
	}
	if err := tx.Commit(); err != nil {
		return "", true, err
	}
	return name, true, nil
}

func (s *MetaStore) DeletePasskey(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	list, err := s.ListPasskeys()
	if err != nil {
		return err
	}
	next := make([]PasskeyRecord, 0, len(list))
	found := false
	for _, item := range list {
		if item.ID == id {
			found = true
			continue
		}
		next = append(next, item)
	}
	if !found {
		return ErrNotFound
	}
	// 防锁死守卫：密码登录已关闭时禁止删除最后一个 Passkey
	if len(next) == 0 && !s.IsPasswordEnabled() {
		return errors.New("cannot delete the last passkey while password login is disabled")
	}
	return s.SetSetting("admin_passkeys", next)
}

// WebSession 表示已认证的真实管理端 Web Cookie 会话（供直连 SSH Grant 绑定、租约上限与登出强踢使用）。
type WebSession struct {
	SessionHash string
	Username    string
	ExpiresAt   time.Time
	CreatedAt   time.Time
}

func (s *MetaStore) CreateWebSession(username string, ttl time.Duration) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(raw)
	exp := s.nowUTC().Add(ttl)
	_, err := s.db.Exec(`INSERT INTO web_sessions(session_hash, username, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		SHA256Hex(token), username, exp.Format(time.RFC3339), s.nowRFC3339())
	return token, exp, err
}

// ValidateWebSession 始终检查会话行，保证其他进程提交的密码重置立即撤销旧 Cookie。
func (s *MetaStore) ValidateWebSession(token string) (*WebSession, bool) {
	sessHash := SHA256Hex(token)
	now := s.nowUTC()
	var user, expStr, createdStr string
	err := s.ro().QueryRow(`SELECT username, expires_at, created_at FROM web_sessions WHERE session_hash = ?`, sessHash).Scan(&user, &expStr, &createdStr)
	if err != nil {
		return nil, false
	}
	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil || !now.Before(exp) {
		_ = s.DeleteWebSessionByHash(sessHash, "web_session_expired")
		return nil, false
	}
	ws := WebSession{
		SessionHash: sessHash,
		Username:    user,
		ExpiresAt:   exp,
		CreatedAt:   parseTime(createdStr),
	}
	return &ws, true
}

// GetWebSessionCreatedAt 返回指定有效 Web 会话的签发时间，供高危凭据变更核验近期认证（P1-05 / G8）。
func (s *MetaStore) GetWebSessionCreatedAt(token string) (time.Time, bool) {
	var createdStr, expStr string
	err := s.ro().QueryRow(`SELECT created_at, expires_at FROM web_sessions WHERE session_hash = ?`, SHA256Hex(token)).Scan(&createdStr, &expStr)
	if err != nil {
		return time.Time{}, false
	}
	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil || s.nowUTC().After(exp) {
		return time.Time{}, false
	}
	ct := parseTime(createdStr)
	if ct.IsZero() {
		return time.Time{}, false
	}
	return ct, true
}

// BackdateWebSessionCreatedAt 仅用于测试或维护工具调整会话签发时间以验证近期重新认证窗口。
func (s *MetaStore) BackdateWebSessionCreatedAt(token string, createdAt time.Time) error {
	sessHash := SHA256Hex(token)
	_, err := s.db.Exec(`UPDATE web_sessions SET created_at = ? WHERE session_hash = ?`,
		createdAt.UTC().Format(time.RFC3339), sessHash)
	return err
}

// DeleteWebSession 在单 SQL 事务内删除指定 Web 会话、撤销其全部直连 SSH Grant/活跃连接，
// 并持久化 Outbox 撤销事件后触发即时推送（绝不吞掉 SQL 错误）。
func (s *MetaStore) DeleteWebSession(token string) error {
	return s.DeleteWebSessionByHash(SHA256Hex(token), "web_session_logout")
}

// DeleteWebSessionByHash 按 session_hash 执行事务性删除并写入直连 SSH 撤销 Outbox。
func (s *MetaStore) DeleteWebSessionByHash(sessHash, reason string) error {
	if reason == "" {
		reason = "web_session_logout"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowUTC()
	nowStr := now.Format(time.RFC3339Nano)
	if _, err := tx.Exec(`DELETE FROM web_sessions WHERE session_hash = ?`, sessHash); err != nil {
		return fmt.Errorf("delete web session: %w", err)
	}
	outboxItems, err := s.revokeDirectSSHBySessionTx(tx, sessHash, reason, now, nowStr)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

// DeleteAllWebSessions 在单 SQL 事务内清空全部 Web 会话（改密、CLI 紧急重置等），
// 同步撤销全部直连 SSH Grant/活跃连接并写入持久化 Outbox 触发即时推送。
func (s *MetaStore) DeleteAllWebSessions() error {
	return s.DeleteAllWebSessionsWithReason("all_web_sessions_revoked")
}

// DeleteAllWebSessionsWithReason 清空全部 Web 会话并记录指定撤销原因。
func (s *MetaStore) DeleteAllWebSessionsWithReason(reason string) error {
	if reason == "" {
		reason = "all_web_sessions_revoked"
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	outboxItems, err := s.deleteAllWebSessionsTx(tx, reason)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

func (s *MetaStore) deleteAllWebSessionsTx(tx *sql.Tx, reason string) ([]model.DirectSSHRevokeOutbox, error) {
	if _, err := tx.Exec("DELETE FROM web_sessions"); err != nil {
		return nil, fmt.Errorf("delete all web sessions: %w", err)
	}
	now := s.nowUTC()
	return s.revokeAllDirectSSHTx(tx, reason, now, now.Format(time.RFC3339Nano))
}

// --- Folders ---

func folderFilter() string {
	if !model.AutomationEnabled() {
		return " AND kind='hosts'"
	}
	return ""
}

func (s *MetaStore) ListFolders(kind string) ([]model.Folder, error) {
	q := `SELECT id, kind, name, sort_order, created_at FROM folders WHERE 1=1` + folderFilter()
	var args []any
	if kind != "" {
		q += ` AND kind = ?`
		args = append(args, kind)
	}
	q += ` ORDER BY kind, sort_order, name`
	rows, err := s.ro().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Folder{}
	for rows.Next() {
		var f model.Folder
		var ca string
		if err := rows.Scan(&f.ID, &f.Kind, &f.Name, &f.SortOrder, &ca); err != nil {
			return nil, err
		}
		f.CreatedAt = parseTime(ca)
		out = append(out, f)
	}
	return out, nil
}

func (s *MetaStore) SaveFolder(f *model.Folder) error {
	if !model.AutomationEnabled() && f.Kind != "hosts" {
		return errors.New("当前构建仅支持主机分组")
	}
	if f.ID == "" {
		f.ID = "fld_" + randHex(8)
	}
	if f.CreatedAt.IsZero() {
		f.CreatedAt = s.nowUTC()
	}
	// 冲突时还需校验库中原分组的类型，不能用相同 ID 的主机分组覆盖不可见记录。
	return requireOneRow(s.db.Exec(`INSERT INTO folders(id, kind, name, sort_order, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, sort_order=excluded.sort_order WHERE 1=1`+folderFilter(),
		f.ID, f.Kind, f.Name, f.SortOrder, f.CreatedAt.Format(time.RFC3339)))
}

func (s *MetaStore) DeleteFolder(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM folders WHERE id = ?`+folderFilter(), id)
	if !model.AutomationEnabled() {
		err = requireOneRow(result, err)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE hosts SET folder_id = '' WHERE folder_id = ?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateHostsCache()
	return nil
}

// --- Hosts & Agent Installations & Bootstrap Tokens ---

// HostRuntimeUpdate 描述 Agent 握手、心跳、配置回报时需要原子落盘的运行时字段。
// 指针字段为 nil 表示不修改，非 nil（含空串/0）表示覆盖写入。
type HostRuntimeUpdate struct {
	Status             model.HostStatus
	AppliedConfigV     int64
	AppliedDigest      *string
	InboundError       *string
	ClockOffsetMs      *int64
	ActualListen       *string
	SSHListening       *string
	SSHActualMode      *string
	SSHError           *string
	PolicyAllowInbound *bool
	PolicyAllowOps     *bool
	PolicySource       *string
	Capabilities       *model.HostCapabilities
	HeartbeatAt        *time.Time
}

func (s *MetaStore) SaveHost(h *model.Host) error {
	now := s.nowUTC()
	if h.ID == "" {
		h.ID = "host_" + randHex(8)
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	h.UpdatedAt = now
	if h.DesiredConfigV <= 0 {
		h.DesiredConfigV = 1
	}
	if h.Tags == nil {
		h.Tags = []string{}
	}
	dataBytes, err := json.Marshal(h)
	if err != nil {
		return err
	}
	capsBytes, err := json.Marshal(h.Capabilities)
	if err != nil {
		return err
	}
	var hb any
	if h.LastHeartbeatAt != nil {
		hb = h.LastHeartbeatAt.UTC().Format(time.RFC3339Nano)
	}
	_, err = s.db.Exec(`INSERT INTO hosts(
			id, name, kind, profile, folder_id, status, active_install_id,
			desired_config_v, applied_config_v, applied_digest, inbound_error, clock_offset_ms, actual_listen,
			retired_gen, last_heartbeat_at, data_json, caps_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, kind=excluded.kind, profile=excluded.profile, folder_id=excluded.folder_id,
			status=excluded.status, active_install_id=excluded.active_install_id,
			desired_config_v=excluded.desired_config_v, applied_config_v=excluded.applied_config_v,
			applied_digest=excluded.applied_digest, inbound_error=excluded.inbound_error,
			clock_offset_ms=excluded.clock_offset_ms, actual_listen=excluded.actual_listen,
			retired_gen=excluded.retired_gen, last_heartbeat_at=excluded.last_heartbeat_at,
			data_json=excluded.data_json, caps_json=excluded.caps_json, updated_at=excluded.updated_at`,
		h.ID, h.Name, string(h.Kind), string(h.Profile), h.FolderID, string(h.Status), h.ActiveInstallID,
		h.DesiredConfigV, h.AppliedConfigV, h.AppliedDigest, h.InboundError, h.ClockOffsetMs, h.ActualListen,
		h.RetiredGen, hb,
		string(dataBytes), string(capsBytes), h.CreatedAt.Format(time.RFC3339), h.UpdatedAt.Format(time.RFC3339))
	if err == nil {
		s.invalidateHostsCache()
		if h.LastHeartbeatAt != nil {
			s.setLatestHeartbeatMem(h.ID, h.LastHeartbeatAt.UTC())
		}
	}
	return err
}

func (s *MetaStore) invalidateHostsCache() {
	s.cacheMu.Lock()
	s.hostsLoaded = false
	s.hostsCached = nil
	s.hostsByID = nil
	s.cacheMu.Unlock()
}

func (s *MetaStore) currentHostsCacheGen() (int64, bool) {
	var gen int64
	if err := s.ro().QueryRow(`SELECT gen FROM cache_versions WHERE key = 'hosts'`).Scan(&gen); err != nil {
		return 0, false
	}
	return gen, true
}

func cloneHost(h model.Host) model.Host {
	h.Capabilities.BuildModules = slices.Clone(h.Capabilities.BuildModules)
	// hm:if network
	h.Capabilities.TraceV4Protocols = slices.Clone(h.Capabilities.TraceV4Protocols)
	h.Capabilities.TraceV6Protocols = slices.Clone(h.Capabilities.TraceV6Protocols)
	// hm:end
	if h.Tags != nil {
		tags := make([]string, len(h.Tags))
		copy(tags, h.Tags)
		h.Tags = tags
	} else {
		h.Tags = []string{}
	}
	if h.PolicyAllowInbound != nil {
		v := *h.PolicyAllowInbound
		h.PolicyAllowInbound = &v
	}
	if h.PolicyAllowOps != nil {
		v := *h.PolicyAllowOps
		h.PolicyAllowOps = &v
	}
	if h.LastHeartbeatAt != nil {
		t := *h.LastHeartbeatAt
		h.LastHeartbeatAt = &t
	}
	return h
}

func (s *MetaStore) setLatestHeartbeatMem(hostID string, hb time.Time) {
	if hostID == "" || hb.IsZero() {
		return
	}
	s.hbMu.Lock()
	if s.latestHeartbeats == nil {
		s.latestHeartbeats = make(map[string]time.Time)
	}
	if cur, ok := s.latestHeartbeats[hostID]; !ok || hb.After(cur) {
		s.latestHeartbeats[hostID] = hb
	}
	s.hbMu.Unlock()
}

// RecordHostHeartbeat 仅在内存记录最新心跳时间戳，留待 60s 批量单事务 FlushHostHeartbeats 落盘。
func (s *MetaStore) RecordHostHeartbeat(hostID string, hb time.Time) {
	if hostID == "" || hb.IsZero() {
		return
	}
	hbUTC := hb.UTC()
	s.hbMu.Lock()
	if s.pendingHeartbeats == nil {
		s.pendingHeartbeats = make(map[string]time.Time)
	}
	if s.latestHeartbeats == nil {
		s.latestHeartbeats = make(map[string]time.Time)
	}
	if cur, ok := s.pendingHeartbeats[hostID]; !ok || hbUTC.After(cur) {
		s.pendingHeartbeats[hostID] = hbUTC
	}
	if cur, ok := s.latestHeartbeats[hostID]; !ok || hbUTC.After(cur) {
		s.latestHeartbeats[hostID] = hbUTC
	}
	s.hbMu.Unlock()
}

// FlushHostHeartbeats 将内存中累积的 last_heartbeat_at 在单事务内批量落盘。
func (s *MetaStore) FlushHostHeartbeats() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.hbMu.Lock()
	if len(s.pendingHeartbeats) == 0 {
		s.hbMu.Unlock()
		return nil
	}
	batch := s.pendingHeartbeats
	s.pendingHeartbeats = make(map[string]time.Time, len(batch))
	s.hbMu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		s.requeueHeartbeats(batch)
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE hosts SET last_heartbeat_at = ? WHERE id = ? AND status NOT IN ('retired', 'maintenance')`)
	if err != nil {
		s.requeueHeartbeats(batch)
		return err
	}
	defer stmt.Close()
	for hostID, hb := range batch {
		if _, err := stmt.Exec(hb.UTC().Format(time.RFC3339Nano), hostID); err != nil {
			s.requeueHeartbeats(batch)
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		s.requeueHeartbeats(batch)
		return err
	}
	// B13：纯心跳列 last_heartbeat_at 已排除出 trg_hosts_cache_upd，最新心跳由 latestHeartbeats 实时合并，无需击穿 hosts 快照缓存
	return nil
}

func (s *MetaStore) requeueHeartbeats(batch map[string]time.Time) {
	s.hbMu.Lock()
	if s.pendingHeartbeats == nil {
		s.pendingHeartbeats = make(map[string]time.Time, len(batch))
	}
	for id, hb := range batch {
		if cur, ok := s.pendingHeartbeats[id]; !ok || hb.After(cur) {
			s.pendingHeartbeats[id] = hb
		}
	}
	s.hbMu.Unlock()
}

func (s *MetaStore) mergeHostHeartbeat(h *model.Host) {
	if h == nil || h.Status == model.HostStatusRetired || h.Status == model.HostStatusMaintenance {
		return
	}
	s.hbMu.Lock()
	hb, ok := s.latestHeartbeats[h.ID]
	s.hbMu.Unlock()
	if !ok {
		return
	}
	if h.LastHeartbeatAt == nil || hb.After(*h.LastHeartbeatAt) {
		t := hb
		h.LastHeartbeatAt = &t
	}
}

func (s *MetaStore) loadHostsSnapshot() ([]model.Host, map[string]int, error) {
	gen, hasGen := s.currentHostsCacheGen()
	if hasGen {
		s.cacheMu.RLock()
		if s.hostsLoaded && s.hostsCacheGen == gen {
			list := s.hostsCached
			byID := s.hostsByID
			s.cacheMu.RUnlock()
			return list, byID, nil
		}
		s.cacheMu.RUnlock()
	}

	s.hostsSFMu.Lock()
	if c := s.hostsSFCall; c != nil && (!hasGen || (c.reqHasGen && c.reqGen == gen)) {
		s.hostsSFMu.Unlock()
		c.wg.Wait()
		if c.err == nil && (!hasGen || (c.resHasGen && c.resGen >= gen)) {
			return c.list, c.byID, nil
		}
		list, byID, _, _, err := s.fetchHostsSnapshot()
		return list, byID, err
	}
	call := &hostsLoadCall{reqGen: gen, reqHasGen: hasGen}
	call.wg.Add(1)
	s.hostsSFCall = call
	s.hostsSFMu.Unlock()

	func() {
		defer func() {
			if r := recover(); r != nil {
				call.err = fmt.Errorf("load hosts snapshot panic: %v", r)
			}
			s.hostsSFMu.Lock()
			if s.hostsSFCall == call {
				s.hostsSFCall = nil
			}
			s.hostsSFMu.Unlock()
			call.wg.Done()
		}()
		call.list, call.byID, call.resGen, call.resHasGen, call.err = s.fetchHostsSnapshot()
	}()
	return call.list, call.byID, call.err
}

func (s *MetaStore) fetchHostsSnapshot() ([]model.Host, map[string]int, int64, bool, error) {
	gen, hasGen := s.currentHostsCacheGen()
	rows, err := s.ro().Query(`SELECT data_json, caps_json, status, active_install_id, desired_config_v, applied_config_v,
		applied_digest, inbound_error, clock_offset_ms, actual_listen,
		ssh_host_pub_key, ssh_host_key_fp, ssh_listening, ssh_actual_mode, ssh_error,
		policy_allow_inbound, policy_allow_ops, policy_source,
		retired_gen, last_heartbeat_at
		FROM hosts ORDER BY name`)
	if err != nil {
		return nil, nil, gen, hasGen, err
	}
	defer rows.Close()
	out := []model.Host{}
	byID := make(map[string]int)
	for rows.Next() {
		var dataJSON, capsJSON, status, activeInst, appliedDigest, inboundErr, actualListen string
		var sshPubKey, sshKeyFP, sshListening, sshActualMode, sshErr, policySource string
		var policyAllowInbound, policyAllowOps sql.NullInt64
		var desiredV, appliedV, clockOffset, retiredGen int64
		var hb sql.NullString
		if err := rows.Scan(&dataJSON, &capsJSON, &status, &activeInst, &desiredV, &appliedV,
			&appliedDigest, &inboundErr, &clockOffset, &actualListen,
			&sshPubKey, &sshKeyFP, &sshListening, &sshActualMode, &sshErr,
			&policyAllowInbound, &policyAllowOps, &policySource,
			&retiredGen, &hb); err != nil {
			return nil, nil, gen, hasGen, err
		}
		h, err := decodeHost(dataJSON, capsJSON, status, activeInst, desiredV, appliedV,
			appliedDigest, inboundErr, clockOffset, actualListen,
			sshPubKey, sshKeyFP, sshListening, sshActualMode, sshErr,
			policyAllowInbound, policyAllowOps, policySource,
			retiredGen, hb)
		if err == nil {
			byID[h.ID] = len(out)
			out = append(out, *h)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, gen, hasGen, err
	}
	if hasGen {
		if curGen, ok := s.currentHostsCacheGen(); ok && curGen == gen {
			s.cacheMu.Lock()
			if !s.hostsLoaded || gen >= s.hostsCacheGen {
				s.hostsLoaded = true
				s.hostsCacheGen = gen
				s.hostsCached = out
				s.hostsByID = byID
			}
			s.cacheMu.Unlock()
		}
	}
	return out, byID, gen, hasGen, nil
}

func (s *MetaStore) GetHost(id string) (*model.Host, error) {
	list, byID, err := s.loadHostsSnapshot()
	if err != nil {
		return nil, err
	}
	idx, ok := byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneHost(list[idx])
	s.mergeHostHeartbeat(&cp)
	return &cp, nil
}

func (s *MetaStore) ListHosts() ([]model.Host, error) {
	list, _, err := s.loadHostsSnapshot()
	if err != nil {
		return nil, err
	}
	out := make([]model.Host, len(list))
	s.hbMu.Lock()
	hasHB := len(s.latestHeartbeats) > 0
	for i := range list {
		cp := cloneHost(list[i])
		if hasHB && cp.Status != model.HostStatusRetired && cp.Status != model.HostStatusMaintenance {
			if hb, ok := s.latestHeartbeats[cp.ID]; ok && (cp.LastHeartbeatAt == nil || hb.After(*cp.LastHeartbeatAt)) {
				t := hb
				cp.LastHeartbeatAt = &t
			}
		}
		out[i] = cp
	}
	s.hbMu.Unlock()
	return out, nil
}

func decodeHost(
	dataJSON, capsJSON, status, activeInst string,
	desiredV, appliedV int64,
	appliedDigest, inboundErr string,
	clockOffset int64,
	actualListen string,
	sshPubKey, sshKeyFP, sshListening, sshActualMode, sshErr string,
	policyAllowInbound, policyAllowOps sql.NullInt64,
	policySource string,
	retiredGen int64,
	hb sql.NullString,
) (*model.Host, error) {
	var h model.Host
	if err := json.Unmarshal([]byte(dataJSON), &h); err != nil {
		return nil, err
	}
	// 构建信息只采信最新的能力上报，兼容未携带此字段的旧 Agent。
	h.Capabilities.BuildModules = nil
	_ = json.Unmarshal([]byte(capsJSON), &h.Capabilities)
	h.Status = model.HostStatus(status)
	h.ActiveInstallID = activeInst
	h.DesiredConfigV = desiredV
	h.AppliedConfigV = appliedV
	h.AppliedDigest = appliedDigest
	h.InboundError = inboundErr
	h.ClockOffsetMs = clockOffset
	h.ActualListen = actualListen
	h.SSHHostPubKey = sshPubKey
	h.SSHHostKeyFP = sshKeyFP
	h.SSHListening = sshListening
	h.SSHActualMode = sshActualMode
	h.SSHError = sshErr
	if policyAllowInbound.Valid {
		v := policyAllowInbound.Int64 != 0
		h.PolicyAllowInbound = &v
	} else {
		h.PolicyAllowInbound = nil
	}
	if policyAllowOps.Valid {
		v := policyAllowOps.Int64 != 0
		h.PolicyAllowOps = &v
	} else {
		h.PolicyAllowOps = nil
	}
	h.PolicySource = policySource
	h.RetiredGen = retiredGen
	if hb.Valid && hb.String != "" {
		t := parseTime(hb.String)
		h.LastHeartbeatAt = &t
	}
	if h.Tags == nil {
		h.Tags = []string{}
	}
	return &h, nil
}

// UpdateHostRuntime 更新节点运行态，严防在途心跳/回报复活已退役或维护中的主机（O-12）。
func (s *MetaStore) UpdateHostRuntime(hostID string, status model.HostStatus, appliedV int64, caps *model.HostCapabilities, hb *time.Time) error {
	return s.UpdateHostRuntimeFields(hostID, HostRuntimeUpdate{
		Status:         status,
		AppliedConfigV: appliedV,
		Capabilities:   caps,
		HeartbeatAt:    hb,
	})
}

// UpdateHostRuntimeFields 更新节点运行态与扩展诊断字段（applied_digest/inbound_error/clock_offset_ms/actual_listen），
// 并严格限定 WHERE status NOT IN ('retired','maintenance')（O-12）。
func (s *MetaStore) UpdateHostRuntimeFields(hostID string, u HostRuntimeUpdate) error {
	sets := []string{"updated_at = ?"}
	args := []any{s.nowRFC3339()}

	if u.Status != "" {
		sets = append(sets, "status = ?")
		args = append(args, string(u.Status))
	}
	if u.AppliedConfigV > 0 {
		sets = append(sets, "applied_config_v = ?")
		args = append(args, u.AppliedConfigV)
	}
	if u.AppliedDigest != nil {
		sets = append(sets, "applied_digest = ?")
		args = append(args, *u.AppliedDigest)
	}
	if u.InboundError != nil {
		sets = append(sets, "inbound_error = ?")
		args = append(args, *u.InboundError)
	}
	if u.ClockOffsetMs != nil {
		sets = append(sets, "clock_offset_ms = ?")
		args = append(args, *u.ClockOffsetMs)
	}
	if u.ActualListen != nil {
		sets = append(sets, "actual_listen = ?")
		args = append(args, *u.ActualListen)
	}
	if u.SSHListening != nil {
		sets = append(sets, "ssh_listening = ?")
		args = append(args, *u.SSHListening)
	}
	if u.SSHActualMode != nil {
		sets = append(sets, "ssh_actual_mode = ?")
		args = append(args, *u.SSHActualMode)
	}
	if u.SSHError != nil {
		sets = append(sets, "ssh_error = ?")
		args = append(args, *u.SSHError)
	}
	if u.PolicyAllowInbound != nil {
		sets = append(sets, "policy_allow_inbound = ?")
		args = append(args, boolInt(*u.PolicyAllowInbound))
	}
	if u.PolicyAllowOps != nil {
		sets = append(sets, "policy_allow_ops = ?")
		args = append(args, boolInt(*u.PolicyAllowOps))
	}
	if u.PolicySource != nil {
		sets = append(sets, "policy_source = ?")
		args = append(args, *u.PolicySource)
	}
	if u.Capabilities != nil {
		cb, err := json.Marshal(u.Capabilities)
		if err != nil {
			return err
		}
		sets = append(sets, "caps_json = ?")
		args = append(args, string(cb))
	}
	if u.HeartbeatAt != nil {
		sets = append(sets, "last_heartbeat_at = ?")
		args = append(args, u.HeartbeatAt.UTC().Format(time.RFC3339Nano))
	}

	args = append(args, hostID)
	q := fmt.Sprintf(`UPDATE hosts SET %s WHERE id = ? AND status NOT IN ('retired', 'maintenance')`, strings.Join(sets, ", "))
	_, err := s.db.Exec(q, args...)
	if err == nil {
		s.invalidateHostsCache()
		if u.HeartbeatAt != nil {
			hbUTC := u.HeartbeatAt.UTC()
			s.hbMu.Lock()
			if s.latestHeartbeats == nil {
				s.latestHeartbeats = make(map[string]time.Time)
			}
			if cur, ok := s.latestHeartbeats[hostID]; !ok || hbUTC.After(cur) {
				s.latestHeartbeats[hostID] = hbUTC
			}
			if pend, ok := s.pendingHeartbeats[hostID]; ok && !pend.After(hbUTC) {
				delete(s.pendingHeartbeats, hostID)
			}
			s.hbMu.Unlock()
		}
	}
	return err
}

func (s *MetaStore) BumpHostDesiredConfig(hostID string) (int64, error) {
	_, err := s.db.Exec(`UPDATE hosts SET desired_config_v = desired_config_v + 1, updated_at = ? WHERE id = ?`, s.nowRFC3339(), hostID)
	if err != nil {
		return 0, err
	}
	s.invalidateHostsCache()
	var v int64
	err = s.ro().QueryRow(`SELECT desired_config_v FROM hosts WHERE id = ?`, hostID).Scan(&v)
	return v, err
}

// DeleteHost 软吊销该主机全部有效安装实例（留存撤销墓碑直至证书自然过期，P0-4b）、
// 自动结案活跃告警（O-15）、清理关联网络探测目标并删除主机记录。
func (s *MetaStore) DeleteHost(hostID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	nowTime := s.nowUTC()
	now := nowTime.Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE agent_installations SET status='revoked', revoked_at=? WHERE host_id=? AND status='active'`, now, hostID); err != nil {
		return err
	}
	outboxItems, err := s.revokeDirectSSHByHostTx(tx, hostID, "host_deleted", nowTime, now)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM net_probe_targets WHERE source_host_id = ? OR target_host_id = ?`, hostID, hostID); err != nil {
		return err
	}
	// hm:if network
	// 全球历史由外键级联删除，在同一事务中先确定需要失效的历史类型。
	var hasChinaTraces, hasGlobalTraces bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM net_traces WHERE source_host_id=?1),
		EXISTS(SELECT 1 FROM global_trace_history WHERE a=?1 OR b=?1)`, hostID).Scan(&hasChinaTraces, &hasGlobalTraces); err != nil {
		return err
	}
	// hm:end
	// 旧库中的路由历史没有外键。即使当前构建未启用网络模块，显式删除主机
	// 也必须清理已有历史，以免切回带网络的版本后残留已删除主机的数据。
	for _, table := range []string{"net_traces", "net_traces_latest"} {
		if !model.NetworkEnabled() {
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				continue
			}
		}
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE source_host_id = ?`, hostID); err != nil {
			return err
		}
	}
	if _, err := resolveHostIncidentsExec(tx, hostID, "host deleted", now); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hosts WHERE id = ?`, hostID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// hm:if network
	s.traceGen.Add(1)
	if hasChinaTraces {
		s.traceHistoryRevision.Store(rand.Text())
	}
	if hasGlobalTraces {
		s.globalHistoryRevision.Store(rand.Text())
	}
	// hm:end
	s.invalidateHostsCache()
	s.invalidateNetProbeTargetsCache()
	s.hbMu.Lock()
	delete(s.pendingHeartbeats, hostID)
	delete(s.latestHeartbeats, hostID)
	s.hbMu.Unlock()
	s.emitSSHRevokeQueued(outboxItems)
	return nil
}

// CreateBootstrapToken 签发一次性短期注册 Token（仅保存哈希）。
func (s *MetaStore) CreateBootstrapToken(hostID string, profile model.AgentProfile, ttl time.Duration) (plainToken string, rec *model.BootstrapToken, err error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	plainToken = "hm_boot_" + hex.EncodeToString(raw)
	rec = &model.BootstrapToken{
		TokenHash: SHA256Hex(plainToken),
		ID:        "boot_" + randHex(6),
		HostID:    hostID,
		Profile:   profile,
		ExpiresAt: s.nowUTC().Add(ttl),
	}
	_, err = s.db.Exec(`INSERT INTO bootstrap_tokens(token_hash, id, host_id, profile, expires_at) VALUES (?, ?, ?, ?, ?)`,
		rec.TokenHash, rec.ID, rec.HostID, string(rec.Profile), rec.ExpiresAt.Format(time.RFC3339))
	return plainToken, rec, err
}

// LookupBootstrapToken 查找并校验 Token（含同公钥安全重试支持）。
func (s *MetaStore) LookupBootstrapToken(plainToken string) (*model.BootstrapToken, error) {
	var bt model.BootstrapToken
	var expStr string
	var consumed sql.NullString
	err := s.ro().QueryRow(`SELECT token_hash, id, host_id, profile, expires_at, consumed_at, bound_pubkey, issued_cert, issued_inst_id FROM bootstrap_tokens WHERE token_hash = ?`,
		SHA256Hex(plainToken)).Scan(&bt.TokenHash, &bt.ID, &bt.HostID, &bt.Profile, &expStr, &consumed, &bt.BoundPubKey, &bt.IssuedCert, &bt.IssuedInstID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	bt.ExpiresAt = parseTime(expStr)
	if consumed.Valid && consumed.String != "" {
		t := parseTime(consumed.String)
		bt.ConsumedAt = &t
	}
	return &bt, nil
}

// ConsumeBootstrapTokenAndBind 在单事务内原子消费未使用的 Token（防并发双消费，P0-4d），
// 将旧安装标记 superseded、写入新安装实例，并将主机状态设为 pending（待首个 Hello 上线，O-12）。
func (s *MetaStore) ConsumeBootstrapTokenAndBind(tokenHash string, inst *model.AgentInstallation, certChainPEM string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.nowRFC3339()
	res, err := tx.Exec(
		`UPDATE bootstrap_tokens SET consumed_at=?, bound_pubkey=?, issued_cert=?, issued_inst_id=? WHERE token_hash=? AND consumed_at IS NULL`,
		now, inst.PubKeySHA256, certChainPEM, inst.ID, tokenHash,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrTokenAlreadyConsumed
	}
	if _, err := tx.Exec(`UPDATE agent_installations SET status='superseded', revoked_at=? WHERE host_id=? AND status='active'`, now, inst.HostID); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO agent_installations(id, host_id, cert_serial, prev_cert_serial, prev_grace_until, pubkey_sha256, status, issued_at, expires_at, agent_version, last_remote_ip)
		VALUES (?, ?, ?, '', NULL, ?, 'active', ?, ?, ?, ?)`,
		inst.ID, inst.HostID, inst.CertSerial, inst.PubKeySHA256,
		inst.IssuedAt.UTC().Format(time.RFC3339), inst.ExpiresAt.UTC().Format(time.RFC3339), inst.AgentVersion, inst.LastRemoteIP); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE hosts SET active_install_id=?, status='pending', updated_at=? WHERE id=?`, inst.ID, now, inst.HostID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.invalidateHostsCache()
	return nil
}

// RotateInstallationCert 在单事务内登记续签后的新证书序列号，并为旧序列号保留 24 小时宽限期（O-04）。
func (s *MetaStore) RotateInstallationCert(hostID, instID, newSerial, newPubSHA string, newExp time.Time) error {
	return s.RotateInstallationCertChecked(hostID, instID, "", newSerial, newPubSHA, newExp)
}

// RotateInstallationCertChecked 在单事务内登记续签后的新证书序列号，并结合当前会话握手证书 presentedSerial 防丢包挤掉宽限期（P0-D）：
//   - 当 presentedSerial != "" 且库内当前 cert_serial != presentedSerial（说明上一轮新证响应丢包未落盘），
//     保留原有 prev_cert_serial 不被未落盘的 oldSerial 覆写，仅刷新 cert_serial=newSerial 与 prev_grace_until=now+24h；
//   - 当 oldSerial == presentedSerial 或 presentedSerial == "" 时，正常将 prev_cert_serial 设为 oldSerial。
func (s *MetaStore) RotateInstallationCertChecked(hostID, instID, presentedSerial, newSerial, newPubSHA string, newExp time.Time) error {
	if newSerial == "" {
		return errors.New("new certificate serial is required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var status, oldSerial, existingPrev string
	err = tx.QueryRow(`SELECT status, cert_serial, prev_cert_serial FROM agent_installations WHERE id = ? AND host_id = ?`, instID, hostID).
		Scan(&status, &oldSerial, &existingPrev)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status != "active" {
		return fmt.Errorf("cannot rotate installation in status %s", status)
	}

	now := s.nowUTC()
	var prevSerial string
	var graceUntil any
	if !strings.EqualFold(oldSerial, newSerial) {
		if presentedSerial != "" && !strings.EqualFold(oldSerial, presentedSerial) {
			if existingPrev != "" {
				prevSerial = existingPrev
			} else {
				prevSerial = presentedSerial
			}
		} else {
			prevSerial = oldSerial
		}
		graceUntil = now.Add(24 * time.Hour).Format(time.RFC3339Nano)
	}
	res, err := tx.Exec(`UPDATE agent_installations
		SET cert_serial=?, prev_cert_serial=?, prev_grace_until=?, pubkey_sha256=?, issued_at=?, expires_at=?
		WHERE id=? AND host_id=? AND status='active'`,
		newSerial, prevSerial, graceUntil, newPubSHA, now.Format(time.RFC3339), newExp.UTC().Format(time.RFC3339), instID, hostID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errors.New("installation update affected 0 rows")
	}
	return tx.Commit()
}

// VerifyInstallationActive 校验 mTLS 客户端证书对应的安装实例仍处于 active，
// 允许匹配当前 cert_serial 或在 24h 宽限期内的 prev_cert_serial；
// 当新 cert_serial 首次握手成功时，立即清空旧宽限期（O-04）。
func (s *MetaStore) VerifyInstallationActive(hostID, instID, certSerial string) error {
	var status, dbSerial, prevSerial string
	var prevGrace sql.NullString
	err := s.ro().QueryRow(`SELECT status, cert_serial, prev_cert_serial, prev_grace_until
		FROM agent_installations WHERE id = ? AND host_id = ?`, instID, hostID).
		Scan(&status, &dbSerial, &prevSerial, &prevGrace)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("unknown installation")
	}
	if err != nil {
		return err
	}
	if status != "active" {
		return fmt.Errorf("installation status is %s", status)
	}
	if strings.EqualFold(dbSerial, certSerial) {
		if prevSerial != "" {
			// 新证书已成功连上，立刻结束旧证书宽限期
			_, _ = s.db.Exec(`UPDATE agent_installations SET prev_cert_serial='', prev_grace_until=NULL WHERE id=? AND host_id=?`, instID, hostID)
		}
		return nil
	}
	if prevSerial != "" && strings.EqualFold(prevSerial, certSerial) && prevGrace.Valid && prevGrace.String != "" {
		graceUntil := parseTime(prevGrace.String)
		if !graceUntil.IsZero() && !s.nowUTC().After(graceUntil) {
			return nil
		}
	}
	return errors.New("certificate serial mismatch")
}

// GetInstallation 查询单条节点安装实例记录（含证书有效期与轮换宽限期，便于自检与告警）。
func (s *MetaStore) GetInstallation(instID string) (*model.AgentInstallation, error) {
	var inst model.AgentInstallation
	var issuedStr, expStr string
	var revStr, graceStr sql.NullString
	err := s.ro().QueryRow(`SELECT id, host_id, cert_serial, prev_cert_serial, prev_grace_until, pubkey_sha256, status, issued_at, expires_at, revoked_at, agent_version, last_remote_ip
		FROM agent_installations WHERE id = ?`, instID).
		Scan(&inst.ID, &inst.HostID, &inst.CertSerial, &inst.PrevCertSerial, &graceStr, &inst.PubKeySHA256, &inst.Status, &issuedStr, &expStr, &revStr, &inst.AgentVersion, &inst.LastRemoteIP)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	inst.IssuedAt = parseTime(issuedStr)
	inst.ExpiresAt = parseTime(expStr)
	if revStr.Valid && revStr.String != "" {
		t := parseTime(revStr.String)
		inst.RevokedAt = &t
	}
	if graceStr.Valid && graceStr.String != "" {
		t := parseTime(graceStr.String)
		inst.PrevGraceUntil = &t
	}
	return &inst, nil
}

// RevokeHostInstallations 吊销节点全部有效证书实例、退役主机并自动结案该主机活跃告警（O-15）。
func (s *MetaStore) RevokeHostInstallations(hostID string) ([]string, error) {
	return s.revokeHostInstallations(hostID, nil)
}

// RevokeExpectedInstallation 仅退役本次卸载针对的安装，避免并发重装被旧命令吊销。
func (s *MetaStore) RevokeExpectedInstallation(hostID, installID string) ([]string, error) {
	return s.revokeHostInstallations(hostID, &installID)
}

func (s *MetaStore) revokeHostInstallations(hostID string, expected *string) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if expected != nil {
		var current string
		if err := tx.QueryRow("SELECT active_install_id FROM hosts WHERE id=?", hostID).Scan(&current); err != nil {
			return nil, err
		}
		if current != *expected {
			return nil, errors.New("主机安装已变更，请核对新安装状态")
		}
	}
	rows, err := tx.Query(`SELECT id FROM agent_installations WHERE host_id = ? AND status = 'active'`, hostID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	now := s.nowRFC3339()
	if _, err := tx.Exec(`UPDATE agent_installations SET status='revoked', revoked_at=?, prev_cert_serial='', prev_grace_until=NULL WHERE host_id=? AND status='active'`, now, hostID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE hosts SET active_install_id='', status='retired', retired_gen=retired_gen+1, updated_at=? WHERE id=?`, now, hostID); err != nil {
		return nil, err
	}
	if _, err := resolveHostIncidentsExec(tx, hostID, "host retired", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.invalidateHostsCache()
	return ids, nil
}

// ListActiveRevokedInstallations 返回全部证书尚未自然过期的已吊销/已替代 inst_id（不限 200 条，P0-4b）。
func (s *MetaStore) ListActiveRevokedInstallations(now time.Time) ([]string, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	rows, err := s.ro().Query(`SELECT id, expires_at FROM agent_installations WHERE status IN ('revoked','superseded') ORDER BY revoked_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id, expStr string
		if rows.Scan(&id, &expStr) == nil {
			exp := parseTime(expStr)
			if exp.IsZero() || exp.After(now) {
				out = append(out, id)
			}
		}
	}
	return out, nil
}

// --- Network Probe Targets ---

// 模板归属只保存在元库，不进入 REST、MCP 或 Agent 消息。
type storedNetProbeTarget struct {
	model.NetProbeTarget
	FromChinaTemplate *bool `json:"from_china_template"`
}

func (s *MetaStore) invalidateNetProbeTargetsCache() {
	s.cacheMu.Lock()
	s.netProbeTargetsGen++
	s.netProbeTargetsLoaded = false
	s.netProbeTargetsCached = nil
	s.netProbeTargetsByID = nil
	s.cacheMu.Unlock()
}

func (s *MetaStore) loadNetProbeTargetsSnapshot() ([]model.NetProbeTarget, map[string]int, error) {
	s.cacheMu.RLock()
	if s.netProbeTargetsLoaded {
		list := s.netProbeTargetsCached
		byID := s.netProbeTargetsByID
		s.cacheMu.RUnlock()
		return list, byID, nil
	}
	gen := s.netProbeTargetsGen
	s.cacheMu.RUnlock()

	rows, err := s.ro().Query(`SELECT data_json, updated_at FROM net_probe_targets ORDER BY created_at`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []model.NetProbeTarget{}
	byID := make(map[string]int)
	for rows.Next() {
		var raw, updated string
		if rows.Scan(&raw, &updated) == nil {
			var t storedNetProbeTarget
			if json.Unmarshal([]byte(raw), &t) == nil {
				t.StoredUpdate = parseTime(updated)
				t.LegacyProbe = t.FromChinaTemplate == nil
				t.NetProbeTarget.FromChinaTemplate = t.FromChinaTemplate != nil && *t.FromChinaTemplate
				byID[t.ID] = len(out)
				out = append(out, t.NetProbeTarget)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	s.cacheMu.Lock()
	if s.netProbeTargetsGen == gen {
		s.netProbeTargetsLoaded = true
		s.netProbeTargetsCached = out
		s.netProbeTargetsByID = byID
	}
	s.cacheMu.Unlock()
	return out, byID, nil
}

// GetNetProbeTarget 按主键点查单个网络探测目标（命中写失效内存快照并返回拷贝）。
func (s *MetaStore) GetNetProbeTarget(id string) (*model.NetProbeTarget, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	list, byID, err := s.loadNetProbeTargetsSnapshot()
	if err != nil {
		return nil, err
	}
	idx, ok := byID[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := list[idx]
	return &cp, nil
}

func (s *MetaStore) ListNetProbeTargets(sourceHostID string) ([]model.NetProbeTarget, error) {
	list, _, err := s.loadNetProbeTargetsSnapshot()
	if err != nil {
		return nil, err
	}
	if sourceHostID == "" {
		out := make([]model.NetProbeTarget, len(list))
		copy(out, list)
		return out, nil
	}
	out := make([]model.NetProbeTarget, 0)
	for i := range list {
		if list[i].SourceHostID == sourceHostID {
			out = append(out, list[i])
		}
	}
	return out, nil
}
