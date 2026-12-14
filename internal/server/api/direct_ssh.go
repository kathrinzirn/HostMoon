package api

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"hostmoon/internal/server/domain"
	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

const (
	sshStepUpChallengeTTL = 2 * time.Minute
	sshStepUpTokenTTL     = 60 * time.Second
	maxSSHStepUpEntries   = 256
)

type sshStepUpChallenge struct {
	SessionHash string
	Action      string // ssh_grant | ssh_migrate_policy
	HostID      string
	TargetUser  string
	Nonce       string
	RPID        string
	Origin      string
	Session     webauthn.SessionData
	ExpiresAt   time.Time
}

type sshStepUpToken struct {
	SessionHash string
	Action      string
	HostID      string
	TargetUser  string
	Nonce       string
	ExpiresAt   time.Time
}

var scriptTagRe = regexp.MustCompile(`(?i)<script(\s|>)`)

func generateCSPNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return base64.RawStdEncoding.EncodeToString(b[:])
}

func isValidSSHStepUpAction(action string) bool {
	return action == "ssh_grant" || action == "ssh_migrate_policy" || action == "ssh_disable_passkey"
}

// requireDirectSSHWebRequest 统一拦截所有非真实 Web Cookie 会话（即使同时携带 Bearer 与 Cookie 也绝不放行）。
func (s *Servers) requireDirectSSHWebRequest(w http.ResponseWriter, r *http.Request, caller domain.Caller) bool {
	w.Header().Set("Cache-Control", "no-store")
	if extractBearer(r) != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "bearer token is strictly forbidden for direct ssh"})
		return false
	}
	if err := domain.RequireDirectSSHWebSession(caller); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return false
	}
	return true
}

func (s *Servers) consumeSSHStepUpToken(sessionHash, action, hostID, targetUser, rawToken string) bool {
	tok := strings.TrimSpace(rawToken)
	if tok == "" {
		return false
	}
	key := storage.SHA256Hex(tok)
	now := time.Now().UTC()

	s.stepupMu.Lock()
	defer s.stepupMu.Unlock()
	ent, ok := s.stepupTokens[key]
	if !ok {
		return false
	}
	// 单次消费：无论是否匹配或过期，只要命中即销毁
	delete(s.stepupTokens, key)
	if now.After(ent.ExpiresAt) {
		return false
	}
	return ent.SessionHash == sessionHash &&
		ent.Action == action &&
		ent.HostID == hostID &&
		ent.TargetUser == targetUser
}

// POST /api/v1/auth/passkey/stepup/begin（独立于 reauth 5 分钟跳过逻辑；强 UV + 绑定 session/action/host/target_user/nonce）
func (s *Servers) handlePasskeyStepUpBegin(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	var req struct {
		Action     string `json:"action"`
		HostID     string `json:"host_id"`
		TargetUser string `json:"target_user"`
	}
	if err := decodeJSONWithLimit(w, r, 4<<10, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	req.Action = strings.TrimSpace(req.Action)
	req.HostID = strings.TrimSpace(req.HostID)
	req.TargetUser = strings.TrimSpace(req.TargetUser)
	if !isValidSSHStepUpAction(req.Action) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid stepup action"})
		return
	}
	if err := model.SafeHostID(req.HostID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid host_id"})
		return
	}
	h, err := s.svc.Meta.GetHost(req.HostID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	boundUser := ""
	if req.Action == "ssh_grant" {
		u, uerr := s.svc.ResolveDirectSSHTargetUser(h, req.TargetUser)
		if uerr != nil {
			writeResult(w, nil, uerr)
			return
		}
		boundUser = u
	}

	user, recs, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if len(recs) == 0 || len(user.creds) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no passkey registered"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	assertion, sess, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	var cidRaw, nonceRaw [16]byte
	if _, err := rand.Read(cidRaw[:]); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	_, _ = rand.Read(nonceRaw[:])
	cid := "su_" + hex.EncodeToString(cidRaw[:])
	nonce := hex.EncodeToString(nonceRaw[:])
	exp := time.Now().UTC().Add(sshStepUpChallengeTTL)

	s.stepupMu.Lock()
	now := time.Now().UTC()
	for k, v := range s.stepupChallenges {
		if now.After(v.ExpiresAt) {
			delete(s.stepupChallenges, k)
		}
	}
	if len(s.stepupChallenges) >= maxSSHStepUpEntries {
		for k := range s.stepupChallenges {
			delete(s.stepupChallenges, k)
			if len(s.stepupChallenges) < maxSSHStepUpEntries {
				break
			}
		}
	}
	s.stepupChallenges[cid] = sshStepUpChallenge{
		SessionHash: caller.SessionHash,
		Action:      req.Action,
		HostID:      req.HostID,
		TargetUser:  boundUser,
		Nonce:       nonce,
		RPID:        rpid,
		Origin:      origin,
		Session:     *sess,
		ExpiresAt:   exp,
	}
	s.stepupMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge_id": cid,
		"options":      assertion.Response,
		"expires_at":   exp,
	})
}

// POST /api/v1/auth/passkey/stepup/finish（强校验 UV 标志与签名计数器，签发 60s 单次绑定令牌）
func (s *Servers) handlePasskeyStepUpFinish(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	var req struct {
		ChallengeID string          `json:"challenge_id"`
		Credential  json.RawMessage `json:"credential"`
	}
	if err := decodeJSONWithLimit(w, r, 32<<10, &req); err != nil || strings.TrimSpace(req.ChallengeID) == "" || len(req.Credential) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid passkey stepup payload"})
		return
	}

	s.stepupMu.Lock()
	ch, ok := s.stepupChallenges[req.ChallengeID]
	if ok {
		delete(s.stepupChallenges, req.ChallengeID)
	}
	s.stepupMu.Unlock()

	if !ok || time.Now().UTC().After(ch.ExpiresAt) || ch.SessionHash != caller.SessionHash {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "passkey stepup challenge expired or session mismatch"})
		return
	}
	wa, rpid, origin, err := newRequestWebAuthn(r)
	if err != nil || rpid != ch.RPID || origin != ch.Origin {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "passkey origin/rpid mismatch"})
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(bytes.NewReader(req.Credential))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "parse assertion failed: " + err.Error()})
		return
	}
	// 强制要求硬件/生物识别 UV 验证标志置位
	if !parsed.Response.AuthenticatorData.Flags.HasUserVerified() {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey.stepup", ch.HostID, "missing UV flag", "denied")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "passkey user verification (UV) required"})
		return
	}
	user, _, err := s.loadAdminWebAuthnUser()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	cred, err := wa.ValidateLogin(user, ch.Session, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey.stepup", ch.HostID, "verification failed", "denied")
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "passkey stepup verification failed"})
		return
	}
	credIDB64 := base64.RawURLEncoding.EncodeToString(cred.ID)
	rawCred, _ := json.Marshal(cred)
	if _, active, uerr := s.svc.Meta.UpdatePasskeyAfterLogin(credIDB64, cred.Authenticator.SignCount, rawCred, time.Now().UTC()); uerr != nil || !active {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "passkey assertion replay or revoked credential"})
		return
	}

	var tokRaw [32]byte
	if _, err := rand.Read(tokRaw[:]); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	plainTok := "hm_su_" + hex.EncodeToString(tokRaw[:])
	tokHash := storage.SHA256Hex(plainTok)
	exp := time.Now().UTC().Add(sshStepUpTokenTTL)

	s.stepupMu.Lock()
	now := time.Now().UTC()
	for k, v := range s.stepupTokens {
		if now.After(v.ExpiresAt) {
			delete(s.stepupTokens, k)
		}
	}
	if len(s.stepupTokens) >= maxSSHStepUpEntries {
		for k := range s.stepupTokens {
			delete(s.stepupTokens, k)
			if len(s.stepupTokens) < maxSSHStepUpEntries {
				break
			}
		}
	}
	s.stepupTokens[tokHash] = sshStepUpToken{
		SessionHash: caller.SessionHash,
		Action:      ch.Action,
		HostID:      ch.HostID,
		TargetUser:  ch.TargetUser,
		Nonce:       ch.Nonce,
		ExpiresAt:   exp,
	}
	s.stepupMu.Unlock()

	s.svc.Meta.WriteAudit(caller.Actor, caller.SourceIP, "auth.passkey.stepup", ch.HostID, "action="+ch.Action, "ok")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"stepup_token": plainTok,
		"expires_at":   exp,
		"action":       ch.Action,
		"host_id":      ch.HostID,
		"target_user":  ch.TargetUser,
	})
}

// POST /api/v1/hosts/{id}/ssh/grant
func (s *Servers) handleIssueDirectSSHGrant(w http.ResponseWriter, r *http.Request, caller domain.Caller, hostID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	var req struct {
		TargetUser      string `json:"target_user"`
		StepUpToken     string `json:"stepup_token"`
		PreferredFamily string `json:"preferred_family"`
		PreferredIP     string `json:"preferred_ip"`
	}
	if r.Body != nil {
		if err := decodeJSONWithLimit(w, r, 4<<10, &req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
	}
	h, err := s.svc.Meta.GetHost(hostID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	if h.Inbound.SSHRequirePasskey {
		targetUser, uerr := s.svc.ResolveDirectSSHTargetUser(h, req.TargetUser)
		if uerr != nil {
			writeResult(w, nil, uerr)
			return
		}
		if !s.consumeSSHStepUpToken(caller.SessionHash, "ssh_grant", hostID, targetUser, req.StepUpToken) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error":       "该高敏主机已开启 Passkey Step-Up，请完成独立 Passkey 生物/硬件验证后重试",
				"code":        "ssh_passkey_stepup_required",
				"action":      "ssh_grant",
				"host_id":     hostID,
				"target_user": targetUser,
			})
			return
		}
	}
	resp, err := s.svc.IssueDirectSSHGrantWithOptions(r.Context(), caller, hostID, req.TargetUser, domain.DirectSSHGrantOptions{
		PreferredFamily: req.PreferredFamily,
		PreferredIP:     req.PreferredIP,
	})
	writeResult(w, resp, err)
}

// GET /api/v1/ssh/grants/{grant_id}
func (s *Servers) handleDirectSSHGrantByID(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	grantID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/ssh/grants/"), "/")
	g, err := s.svc.GetDirectSSHGrant(caller, grantID)
	writeResult(w, g, err)
}

// GET /api/v1/ssh/connections
func (s *Servers) handleDirectSSHConnections(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	hostID := strings.TrimSpace(r.URL.Query().Get("host_id"))
	list, err := s.svc.ListDirectSSHConnections(caller, hostID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": list})
}

// POST /api/v1/ssh/connections/{connection_id}/revoke
func (s *Servers) handleDirectSSHConnectionSubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/ssh/connections/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[1] != "revoke" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil {
		_ = decodeJSONWithLimit(w, r, 4<<10, &req)
	}
	st, err := s.svc.RevokeDirectSSHConnection(r.Context(), caller, parts[0], req.Reason)
	writeResult(w, st, err)
}

// POST /api/v1/hosts/{id}/ssh/migrate-policy（Opus P1-c）
func (s *Servers) handleMigrateHostSSHPolicy(w http.ResponseWriter, r *http.Request, caller domain.Caller, hostID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	var req struct {
		ListenAddr  string `json:"listen_addr"`
		Confirm     bool   `json:"confirm"`
		StepUpToken string `json:"stepup_token"`
	}
	if err := decodeJSONWithLimit(w, r, 4<<10, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "confirm=true is required for local policy migration"})
		return
	}
	h, err := s.svc.Meta.GetHost(hostID)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	if h.Kind != model.HostKindAgent || h.Profile == model.ProfileMonitorOnly || !h.Modules.Ops || (h.PolicyAllowOps != nil && !*h.PolicyAllowOps) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "policy migration is forbidden on monitor-only or ops-disabled host"})
		return
	}
	// P0-1：网页触发本机策略迁移无条件强制 Passkey UV Step-Up（DB 错误 fail-closed 返回 500，未绑 Passkey 返回 403 拒绝）
	pks, perr := s.svc.Meta.ListPasskeys()
	if perr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to verify passkey state"})
		return
	}
	if len(pks) == 0 {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "网页触发本机策略迁移必须先绑定至少一个 Passkey（或直接登录节点执行 hostmoon-agent policy enable-inbound）",
			"code":  "passkey_required_for_migration",
		})
		return
	}
	if !s.consumeSSHStepUpToken(caller.SessionHash, "ssh_migrate_policy", hostID, "", req.StepUpToken) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error":   "本机策略迁移需要完成独立 Passkey 强验证",
			"code":    "ssh_passkey_stepup_required",
			"action":  "ssh_migrate_policy",
			"host_id": hostID,
		})
		return
	}
	res, err := s.svc.MigrateHostSSHPolicy(r.Context(), caller, hostID, req.ListenAddr)
	writeResult(w, res, err)
}

// POST /api/v1/hosts/ssh/batch-enable
func (s *Servers) handleBatchEnableDirectSSH(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	var req struct {
		HostIDs             []string `json:"host_ids"`
		DefaultListenPort   int      `json:"default_listen_port"`
		OpenInboundIfNeeded *bool    `json:"open_inbound_if_needed"`
	}
	if r.Body != nil {
		if err := decodeJSONWithLimit(w, r, 16<<10, &req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
	}
	openInbound := true
	if req.OpenInboundIfNeeded != nil {
		openInbound = *req.OpenInboundIfNeeded
	}
	res, err := s.svc.BatchEnableDirectSSH(caller, req.HostIDs, req.DefaultListenPort, openInbound)
	writeResult(w, res, err)
}

// GET / PUT /api/v1/settings/direct-ssh
func (s *Servers) handleDirectSSHSettings(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if !s.requireDirectSSHWebRequest(w, r, caller) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.svc.GetDirectSSHSettings(caller)
		writeResult(w, cfg, err)
	case http.MethodPut:
		// 拒绝当前版本不支持的字段，避免空配置覆盖已保存的直连偏好。
		var req *model.DirectSSHSettings
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || req == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		cfg, err := s.svc.UpdateDirectSSHSettings(caller, *req)
		writeResult(w, cfg, err)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}
