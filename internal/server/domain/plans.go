package domain

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/alerting"
	"hostmoon/internal/server/storage"
)

// HandleTelegramCallback 校验 Telegram 回调的 chat_id 白名单、可选 webhook_secret 头、可选 admin_user_ids 白名单、
// 绑定 chat_id 的 HMAC 签名及过期时间，支持确认告警与静默 1 小时。
func (s *Service) HandleTelegramCallback(_ context.Context, chatID, fromUserID, fromUser, callbackData, secretTokenHeader, sourceIP string) (map[string]any, error) {
	chatID = strings.TrimSpace(chatID)
	fromUserID = strings.TrimSpace(fromUserID)
	callbackData = strings.TrimSpace(callbackData)
	secretTokenHeader = strings.TrimSpace(secretTokenHeader)
	if chatID == "" || callbackData == "" {
		return nil, errors.New("missing chat_id or callback_data")
	}
	channels, err := s.Meta.ListAlertChannels()
	if err != nil {
		return nil, err
	}

	var verifiedPayload string
	var matchedChannel string
	var denyReason string
	for _, ch := range channels {
		if !ch.Enabled || ch.Kind != "telegram" || ch.Config == nil {
			continue
		}
		allowedChat := channelConfigString(ch.Config, "chat_id")
		if allowedChat != chatID {
			continue
		}
		// 若渠道配置了 Telegram Webhook Secret Token，强制校验请求头 X-Telegram-Bot-Api-Secret-Token
		if wantSec := channelWebhookSecret(ch.Config); wantSec != "" {
			if len(secretTokenHeader) != len(wantSec) || subtle.ConstantTimeCompare([]byte(secretTokenHeader), []byte(wantSec)) != 1 {
				denyReason = "invalid telegram secret token header"
				continue
			}
		}
		// 若渠道配置了 admin_user_ids 白名单，仅允许白名单中的成员触发回调
		if allowedUsers := channelStringSlice(ch.Config, "admin_user_ids"); len(allowedUsers) > 0 {
			allowed := false
			for _, u := range allowedUsers {
				if fromUserID != "" && u == fromUserID {
					allowed = true
					break
				}
			}
			if !allowed {
				denyReason = "telegram sender not in admin_user_ids"
				continue
			}
		}
		secret := alerting.TelegramCallbackSecret(ch)
		if payload, ok := alerting.VerifyCallbackDataForChat(secret, chatID, callbackData); ok {
			verifiedPayload = payload
			matchedChannel = ch.Name
			break
		}
	}
	if verifiedPayload == "" {
		if denyReason == "" {
			denyReason = "invalid chat_id or signature"
		}
		s.Meta.WriteAudit("telegram:"+chatID, sourceIP, "telegram.callback", "", denyReason, "denied")
		return nil, fmt.Errorf("%w: %s", ErrForbidden, denyReason)
	}

	actor := "telegram:" + chatID
	if strings.TrimSpace(fromUser) != "" {
		actor = "telegram:" + strings.TrimSpace(fromUser) + "(" + chatID + ")"
	} else if fromUserID != "" {
		actor = "telegram:uid:" + fromUserID + "(" + chatID + ")"
	}
	parts := strings.Split(verifiedPayload, ":")

	switch parts[0] {
	case "ack":
		if len(parts) < 3 {
			return nil, fmt.Errorf("%w: ack callback missing expiry", ErrForbidden)
		}
		expUnix, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || time.Now().UTC().Unix() > expUnix {
			return nil, fmt.Errorf("%w: ack callback expired", ErrForbidden)
		}
		incID := parts[1]
		if err := s.Meta.AckIncident(incID, actor); err != nil {
			return nil, err
		}
		s.Meta.WriteAudit(actor, sourceIP, "alert.ack", incID, "via=telegram channel="+matchedChannel, "ok")
		return map[string]any{"ok": true, "action": "ack", "incident_id": incID}, nil

	case "sil":
		if len(parts) < 3 {
			return nil, fmt.Errorf("%w: silence callback missing expiry", ErrForbidden)
		}
		expUnix, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || time.Now().UTC().Unix() > expUnix {
			return nil, fmt.Errorf("%w: silence callback expired", ErrForbidden)
		}
		ruleID := parts[1]
		rules, err := s.Meta.ListAlertRules()
		if err != nil {
			return nil, err
		}
		for i := range rules {
			if rules[i].ID == ruleID {
				until := time.Now().UTC().Add(1 * time.Hour)
				rules[i].SilencedUntil = &until
				if err := s.Meta.SaveAlertRule(&rules[i]); err != nil {
					return nil, err
				}
				s.Meta.WriteAudit(actor, sourceIP, "alert.silence", ruleID, "duration=1h via=telegram", "ok")
				return map[string]any{"ok": true, "action": "silence", "rule_id": ruleID, "silenced_until": until}, nil
			}
		}
		return nil, storage.ErrNotFound

	default:
		return nil, fmt.Errorf("unknown callback action: %s", parts[0])
	}
}

func channelConfigString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

func channelWebhookSecret(cfg map[string]any) string {
	for _, k := range []string{"webhook_secret", "secret_token"} {
		if s := channelConfigString(cfg, k); s != "" && s != storage.SecretPlaceholder {
			return s
		}
	}
	return ""
}

func channelStringSlice(cfg map[string]any, key string) []string {
	if cfg == nil {
		return nil
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch x := v.(type) {
	case string:
		for _, p := range strings.Split(x, ",") {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, p := range x {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
	case []any:
		for _, elem := range x {
			switch e := elem.(type) {
			case string:
				if s := strings.TrimSpace(e); s != "" {
					out = append(out, s)
				}
			case float64:
				out = append(out, strconv.FormatInt(int64(e), 10))
			case int64:
				out = append(out, strconv.FormatInt(e, 10))
			case int:
				out = append(out, strconv.Itoa(e))
			}
		}
	}
	return out
}
