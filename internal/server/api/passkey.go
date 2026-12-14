package api

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

const (
	passkeySessionTTL  = 3 * time.Minute
	maxPasskeySessions = 256
	recentAuthWindow   = 5 * time.Minute // 高危凭据变更（绑定/撤销 Passkey、关闭密码）的近期重新认证有效窗（P1-05 / G8）
	maxReauthProofs    = 256
)

type reauthProof struct {
	Action    string
	ExpiresAt time.Time
}

type passkeyChallengeEntry struct {
	Kind        string // register | login | reauth
	SessionHash string // register / reauth 绑定当前 Web 会话哈希，防跨会话盗用 challenge
	Action      string // reauth 绑定的具体高危操作名
	RPID        string
	Origin      string
	Session     webauthn.SessionData
	ExpiresAt   time.Time
}

type adminWebAuthnUser struct {
	id    []byte
	creds []webauthn.Credential
}

func (u adminWebAuthnUser) WebAuthnID() []byte                         { return u.id }
func (u adminWebAuthnUser) WebAuthnName() string                       { return "admin" }
func (u adminWebAuthnUser) WebAuthnDisplayName() string                { return "HostMoon Admin" }
func (u adminWebAuthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (s *Servers) loadAdminWebAuthnUser() (adminWebAuthnUser, []storage.PasskeyRecord, error) {
	uid, err := s.svc.Meta.GetOrCreateAdminWebAuthnUID()
	if err != nil {
		return adminWebAuthnUser{}, nil, err
	}
	recs, err := s.svc.Meta.ListPasskeys()
	if err != nil {
		return adminWebAuthnUser{}, nil, err
	}
	creds := make([]webauthn.Credential, 0, len(recs))
	for _, r := range recs {
		var c webauthn.Credential
		if err := json.Unmarshal(r.CredJSON, &c); err == nil && len(c.ID) > 0 {
			creds = append(creds, c)
		}
	}
	return adminWebAuthnUser{id: uid, creds: creds}, recs, nil
}

func newRequestWebAuthn(r *http.Request) (*webauthn.WebAuthn, string, string, error) {
	hostPort := strings.TrimSpace(r.Host)
	if hostPort == "" {
		return nil, "", "", errors.New("missing Host header")
	}
	rpid := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil && h != "" {
		rpid = h
	}
	rpid = strings.Trim(rpid, "[]")
	scheme := requestScheme(r)
	origin := scheme + "://" + hostPort
	wa, err := webauthn.New(&webauthn.Config{
		RPDisplayName: "HostMoon",
		RPID:          rpid,
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationRequired,
		},
		AttestationPreference:             protocol.PreferNoAttestation,
		ExtensionsUnsolicitedOutputPolicy: protocol.UnsolicitedOutputPolicyIgnore,
	})
	if err != nil {
		return nil, "", "", err
	}
	return wa, rpid, origin, nil
}

func (s *Servers) savePasskeySession(entry passkeyChallengeEntry) (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	sid := hex.EncodeToString(buf)
	now := time.Now().UTC()

	s.passkeyMu.Lock()
	defer s.passkeyMu.Unlock()
	for k, v := range s.passkeySessions {
		if now.After(v.ExpiresAt) {
			delete(s.passkeySessions, k)
		}
	}
	if len(s.passkeySessions) >= maxPasskeySessions {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range s.passkeySessions {
			if oldestKey == "" || v.ExpiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.ExpiresAt
			}
		}
		if oldestKey != "" {
			delete(s.passkeySessions, oldestKey)
		}
	}
	s.passkeySessions[sid] = entry
	return sid, nil
}

func (s *Servers) consumePasskeySession(sid, kind string) (passkeyChallengeEntry, bool) {
	s.passkeyMu.Lock()
	defer s.passkeyMu.Unlock()
	entry, ok := s.passkeySessions[sid]
	if !ok {
		return passkeyChallengeEntry{}, false
	}
	delete(s.passkeySessions, sid)
	if entry.Kind != kind || time.Now().UTC().After(entry.ExpiresAt) {
		return passkeyChallengeEntry{}, false
	}
	return entry, true
}

func verifySameOriginAuthPost(r *http.Request) error {
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" && sfs != "none" {
		return errors.New("cross-site auth request blocked")
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) || !strings.EqualFold(u.Scheme, requestScheme(r)) {
			return errors.New("cross-origin auth request blocked")
		}
		return nil
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, strings.TrimSpace(r.Host)) || !strings.EqualFold(u.Scheme, requestScheme(r)) {
			return errors.New("cross-origin auth referer blocked")
		}
		return nil
	}
	if sfs == "same-origin" {
		return nil
	}
	return errors.New("missing Origin/Referer/Sec-Fetch-Site header on auth POST")
}

// GET /api/v1/auth/passkey/status（公开）：告知登录页 Passkey 与密码登录开关状态
func (s *Servers) handlePasskeyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	recs, _ := s.svc.Meta.ListPasskeys()
	writeJSON(w, 200, map[string]any{
		"has_passkey":      len(recs) > 0,
		"passkey_count":    len(recs),
		"password_enabled": s.svc.Meta.IsPasswordEnabled(),
	})
}

// POST /api/v1/auth/passkey/login/begin（公开）
func (s *Servers) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := verifySameOriginAuthPost(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	var pol model.AccessPolicy
	_ = s.svc.Meta.GetSetting("access_policy", &pol)
	ip := resolveClientIP(r, pol.TrustedProxies)
	if !s.loginIPLimit.Allow("pk_ip:"+ip, 20) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many passkey login attempts"})
		return
	}

	user, recs, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if len(recs) == 0 || len(user.creds) == 0 {
		writeJSON(w, 404, map[string]any{"error": "no passkey registered"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	assertion, sess, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	sid, err := s.savePasskeySession(passkeyChallengeEntry{
		Kind:      "login",
		RPID:      rpid,
		Origin:    origin,
		Session:   *sess,
		ExpiresAt: time.Now().UTC().Add(passkeySessionTTL),
	})
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"session_id": sid,
		"publicKey":  assertion.Response,
	})
}

// POST /api/v1/auth/passkey/login/finish（公开）
func (s *Servers) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := verifySameOriginAuthPost(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	var pol model.AccessPolicy
	_ = s.svc.Meta.GetSetting("access_policy", &pol)
	ip := resolveClientIP(r, pol.TrustedProxies)
	if !s.loginIPLimit.Allow("pk_ip:"+ip, 20) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many passkey login attempts"})
		return
	}

	var req struct {
		SessionID  string          `json:"session_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSONWithLimit(w, r, 32<<10, &req); err != nil || strings.TrimSpace(req.SessionID) == "" || len(req.Credential) == 0 {
		writeJSON(w, 400, map[string]any{"error": "invalid passkey assertion payload"})
		return
	}
	entry, ok := s.consumePasskeySession(req.SessionID, "login")
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "passkey login challenge expired or invalid"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil || rpid != entry.RPID || origin != entry.Origin {
		writeJSON(w, 403, map[string]any{"error": "passkey origin/rpid mismatch"})
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(req.Credential))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "parse assertion failed: " + err.Error()})
		return
	}
	user, _, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	cred, err := wa.ValidateLogin(user, entry.Session, parsed)
	if err != nil {
		s.svc.Meta.WriteAudit("admin", ip, "auth.passkey_login", "admin", err.Error(), "denied")
		writeJSON(w, 401, map[string]any{"error": "passkey verification failed: " + err.Error()})
		return
	}
	if cred.Authenticator.CloneWarning {
		s.svc.Meta.WriteAudit("admin", ip, "auth.passkey_login", "admin", "cloned authenticator sign count detected", "denied")
		writeJSON(w, 401, map[string]any{"error": "passkey sign count anomaly detected (possible cloned authenticator)"})
		return
	}

	// 单事务原子校验凭据仍有效、校验 SignCount 防并发覆写、更新凭据并签发会话，彻底消除撤销与签发之间的竞态（P1-04 / G8）
	now := time.Now().UTC()
	credIDB64 := base64.RawURLEncoding.EncodeToString(cred.ID)
	rawCred, _ := json.Marshal(cred)
	credName, tok, exp, err := s.svc.Meta.CompletePasskeyLogin(
		credIDB64,
		cred.Authenticator.SignCount,
		rawCred,
		now,
		"admin",
		7*24*time.Hour,
	)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			s.svc.Meta.WriteAudit("admin", ip, "auth.passkey_login", "admin", "credential revoked during login", "denied")
			writeJSON(w, 401, map[string]any{"error": "passkey credential has been revoked"})
			return
		}
		if errors.Is(err, storage.ErrPasskeySignCountConflict) {
			s.svc.Meta.WriteAudit("admin", ip, "auth.passkey_login", "admin", "concurrent sign count conflict", "denied")
			writeJSON(w, 401, map[string]any{"error": "passkey assertion replay or sign count conflict"})
			return
		}
		writeJSON(w, 500, map[string]any{"error": "complete passkey login failed: " + err.Error()})
		return
	}
	if credName == "" {
		credName = "passkey"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{
		Name:     "hm_session",
		Value:    tok,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   requestScheme(r) == "https",
	})
	s.svc.Meta.WriteAudit("admin:passkey", ip, "auth.passkey_login", "admin", "device="+credName, "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "username": "admin", "via": "passkey", "expires_at": exp})
}

// GET /api/v1/auth/passkeys（需 Web 管理会话）
func (s *Servers) handleListPasskeys(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	recs, err := s.svc.Meta.ListPasskeys()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	type item struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		CreatedAt  time.Time  `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	}
	out := make([]item, 0, len(recs))
	for _, rec := range recs {
		out = append(out, item{
			ID:         rec.ID,
			Name:       rec.Name,
			CreatedAt:  rec.CreatedAt,
			LastUsedAt: rec.LastUsedAt,
		})
	}
	writeJSON(w, 200, map[string]any{
		"password_enabled": s.svc.Meta.IsPasswordEnabled(),
		"passkeys":         out,
	})
}

func (s *Servers) currentSessionHash(r *http.Request) (string, string, bool) {
	c, err := r.Cookie("hm_session")
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return "", "", false
	}
	return c.Value, storage.SHA256Hex(c.Value), true
}

func (s *Servers) grantRecentAuth(sessHash, action string) time.Time {
	exp := time.Now().UTC().Add(recentAuthWindow)
	key := sessHash + "|" + action
	s.reauthMu.Lock()
	defer s.reauthMu.Unlock()
	now := time.Now().UTC()
	for k, p := range s.reauthProofs {
		if now.After(p.ExpiresAt) {
			delete(s.reauthProofs, k)
		}
	}
	if len(s.reauthProofs) >= maxReauthProofs {
		for k := range s.reauthProofs {
			delete(s.reauthProofs, k)
			if len(s.reauthProofs) < maxReauthProofs {
				break
			}
		}
	}
	s.reauthProofs[key] = reauthProof{Action: action, ExpiresAt: exp}
	return exp
}

func isValidReauthAction(action string) bool {
	switch action {
	case "passkey_register", "passkey_delete", "disable_password", "enable_password":
		return true
	default:
		return false
	}
}

// claimRecentAuth 要求高危凭据变更（绑定/删除 Passkey、关闭/重新启用密码）必须满足：
// 1. 同会话持有一份未过期、绑定该具体 action 的重新认证证明（当 consume=true 时在锁内原子领取并删除，并发仅 1 次成功，G8）；
// 2. 或处于刚完成强认证登录后的 5 分钟新会话窗口内。
func (s *Servers) claimRecentAuth(w http.ResponseWriter, r *http.Request, action string, consume bool) (string, bool) {
	rawTok, sessHash, ok := s.currentSessionHash(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin web session required"})
		return "", false
	}
	now := time.Now().UTC()
	key := sessHash + "|" + action

	s.reauthMu.Lock()
	proof, hasProof := s.reauthProofs[key]
	if hasProof {
		if now.After(proof.ExpiresAt) {
			delete(s.reauthProofs, key)
			hasProof = false
		} else if consume {
			// 在锁内原子领取并销毁一次性证明，防止同一份证明被并发双用（G8）
			delete(s.reauthProofs, key)
		}
	}
	s.reauthMu.Unlock()
	if hasProof {
		return sessHash, true
	}
	// G8：enable_password（无密码模式下重新启用密码登录）必须持有经 Passkey UV 签发的显式证明，
	// 严禁按 web_sessions.created_at 放行（防止 5 分钟内由密码登录创建的旧会话在关闭密码后免 UV 重开密码）。
	if action != "enable_password" {
		if createdAt, ok := s.svc.Meta.GetWebSessionCreatedAt(rawTok); ok && now.Sub(createdAt) <= recentAuthWindow {
			return sessHash, true
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error":  "该高危凭据变更需要 5 分钟内重新认证，请重新验证密码或 Passkey 后重试",
		"code":   "reauth_required",
		"action": action,
	})
	return "", false
}

// POST /api/v1/auth/reauth（需 Web 管理会话；密码模式用于获取同会话、同操作的 5 分钟重新认证证明，P1-05 / G8）
func (s *Servers) handleReauthPassword(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	_, sessHash, ok := s.currentSessionHash(r)
	if !ok {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	if !s.svc.Meta.IsPasswordEnabled() {
		writeJSON(w, 400, map[string]any{"error": "密码登录已关闭，请使用 Passkey 重新认证"})
		return
	}
	var req struct {
		Password string `json:"password"`
		Action   string `json:"action"`
	}
	if err := decodeJSONWithLimit(w, r, maxLoginBodyBytes, &req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid json"})
		return
	}
	action := strings.TrimSpace(req.Action)
	if !isValidReauthAction(action) || action == "enable_password" {
		writeJSON(w, 400, map[string]any{"error": "invalid reauth action"})
		return
	}
	select {
	case s.argonSem <- struct{}{}:
		defer func() { <-s.argonSem }()
	case <-time.After(3 * time.Second):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "authentication service busy"})
		return
	}
	if !s.svc.Meta.VerifyAdminPassword("admin", req.Password) {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.reauth", action, "wrong password", "denied")
		writeJSON(w, 401, map[string]any{"error": "password incorrect"})
		return
	}
	exp := s.grantRecentAuth(sessHash, action)
	w.Header().Set("Cache-Control", "no-store")
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.reauth", action, "via=password", "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "action": action, "expires_at": exp})
}

// POST /api/v1/auth/passkey/reauth/begin（需 Web 管理会话；Passkey UV 强校验重新认证，P1-05 / G8）
func (s *Servers) handlePasskeyReauthBegin(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	_, sessHash, ok := s.currentSessionHash(r)
	if !ok {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if err := decodeJSONWithLimit(w, r, 4<<10, &req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid json"})
		return
	}
	action := strings.TrimSpace(req.Action)
	if !isValidReauthAction(action) {
		writeJSON(w, 400, map[string]any{"error": "invalid reauth action"})
		return
	}
	user, recs, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	if len(recs) == 0 || len(user.creds) == 0 {
		writeJSON(w, 404, map[string]any{"error": "no passkey registered"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	assertion, sess, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	sid, err := s.savePasskeySession(passkeyChallengeEntry{
		Kind:        "reauth",
		SessionHash: sessHash,
		Action:      action,
		RPID:        rpid,
		Origin:      origin,
		Session:     *sess,
		ExpiresAt:   time.Now().UTC().Add(passkeySessionTTL),
	})
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"session_id": sid, "action": action, "publicKey": assertion.Response})
}

// POST /api/v1/auth/passkey/reauth/finish（需 Web 管理会话；核验同会话绑定与 UV 断言后授予 5 分钟重新认证证明）
func (s *Servers) handlePasskeyReauthFinish(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	_, sessHash, ok := s.currentSessionHash(r)
	if !ok {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	var req struct {
		SessionID  string          `json:"session_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSONWithLimit(w, r, 32<<10, &req); err != nil || strings.TrimSpace(req.SessionID) == "" || len(req.Credential) == 0 {
		writeJSON(w, 400, map[string]any{"error": "invalid passkey assertion payload"})
		return
	}
	entry, ok := s.consumePasskeySession(req.SessionID, "reauth")
	if !ok || entry.SessionHash != sessHash {
		writeJSON(w, 400, map[string]any{"error": "passkey reauth challenge expired or session mismatch"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil || rpid != entry.RPID || origin != entry.Origin {
		writeJSON(w, 403, map[string]any{"error": "passkey origin/rpid mismatch"})
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(req.Credential))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "parse assertion failed: " + err.Error()})
		return
	}
	user, _, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	cred, err := wa.ValidateLogin(user, entry.Session, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.reauth", entry.Action, "passkey verification failed", "denied")
		writeJSON(w, 401, map[string]any{"error": "passkey reauth verification failed"})
		return
	}
	credIDB64 := base64.RawURLEncoding.EncodeToString(cred.ID)
	rawCred, _ := json.Marshal(cred)
	if _, active, uerr := s.svc.Meta.UpdatePasskeyAfterLogin(credIDB64, cred.Authenticator.SignCount, rawCred, time.Now().UTC()); uerr != nil || !active {
		if errors.Is(uerr, storage.ErrPasskeySignCountConflict) {
			s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.reauth", entry.Action, "concurrent sign count conflict", "denied")
			writeJSON(w, 401, map[string]any{"error": "passkey assertion replay or sign count conflict"})
			return
		}
		writeJSON(w, 401, map[string]any{"error": "passkey credential revoked"})
		return
	}
	exp := s.grantRecentAuth(sessHash, entry.Action)
	w.Header().Set("Cache-Control", "no-store")
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.reauth", entry.Action, "via=passkey", "ok")
	writeJSON(w, 200, map[string]any{"ok": true, "action": entry.Action, "expires_at": exp})
}

// POST /api/v1/auth/passkeys/register/begin（需 Web 管理会话 + 近期重新认证；此处仅检查，finish 原子消费）
func (s *Servers) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	sessHash, ok := s.claimRecentAuth(w, r, "passkey_register", false)
	if !ok {
		return
	}
	user, _, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(user.creds))
	for _, c := range user.creds {
		exclude = append(exclude, protocol.CredentialDescriptor{
			Type:         protocol.PublicKeyCredentialType,
			CredentialID: c.ID,
		})
	}
	creation, sess, err := wa.BeginRegistration(user, webauthn.WithExclusions(exclude))
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	sid, err := s.savePasskeySession(passkeyChallengeEntry{
		Kind:        "register",
		SessionHash: sessHash,
		RPID:        rpid,
		Origin:      origin,
		Session:     *sess,
		ExpiresAt:   time.Now().UTC().Add(passkeySessionTTL),
	})
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{
		"session_id": sid,
		"publicKey":  creation.Response,
	})
}

// POST /api/v1/auth/passkeys/register/finish（需 Web 管理会话 + 原子领取近期重新认证证明 + 同会话绑定）
func (s *Servers) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	sessHash, ok := s.claimRecentAuth(w, r, "passkey_register", true)
	if !ok {
		return
	}
	var req struct {
		SessionID  string          `json:"session_id"`
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSONWithLimit(w, r, 32<<10, &req); err != nil || strings.TrimSpace(req.SessionID) == "" || len(req.Credential) == 0 {
		writeJSON(w, 400, map[string]any{"error": "invalid passkey registration payload"})
		return
	}
	entry, ok := s.consumePasskeySession(req.SessionID, "register")
	if !ok || entry.SessionHash != sessHash {
		writeJSON(w, 400, map[string]any{"error": "passkey registration challenge expired or session mismatch"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil || rpid != entry.RPID || origin != entry.Origin {
		writeJSON(w, 403, map[string]any{"error": "passkey origin/rpid mismatch"})
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(bytes.NewReader(req.Credential))
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "parse attestation failed: " + err.Error()})
		return
	}
	user, _, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	cred, err := wa.CreateCredential(user, entry.Session, parsed)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": "passkey attestation failed: " + err.Error()})
		return
	}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	idBuf := make([]byte, 6)
	_, _ = rand.Read(idBuf)
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = fmt.Sprintf("Passkey · %s", time.Now().Format("2006-01-02"))
	}
	rec := storage.PasskeyRecord{
		ID:        "pk_" + hex.EncodeToString(idBuf),
		Name:      name,
		CredIDB64: base64.RawURLEncoding.EncodeToString(cred.ID),
		CredJSON:  rawCred,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.svc.Meta.SavePasskey(rec); err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey_register", rec.ID, "name="+rec.Name, "ok")
	writeJSON(w, 201, map[string]any{
		"id":         rec.ID,
		"name":       rec.Name,
		"created_at": rec.CreatedAt,
	})
}

// DELETE /api/v1/auth/passkeys/{id}（需 Web 管理会话 + 原子领取近期重新认证证明）
func (s *Servers) handlePasskeySubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/auth/passkeys/")
	if rest == "register/begin" {
		s.handlePasskeyRegisterBegin(w, r, caller)
		return
	}
	if rest == "register/finish" {
		s.handlePasskeyRegisterFinish(w, r, caller)
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !caller.CanAdmin() || caller.TokenID != "" {
		writeJSON(w, 403, map[string]any{"error": "admin web session required"})
		return
	}
	id := strings.Trim(rest, "/")
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.claimRecentAuth(w, r, "passkey_delete", true); !ok {
		return
	}
	if err := s.svc.Meta.DeletePasskey(id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, 404, map[string]any{"error": "passkey not found"})
			return
		}
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey_delete", id, "", "ok")
	writeJSON(w, 200, map[string]any{"deleted": true, "id": id})
}
