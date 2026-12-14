package alerting

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

var errUnchangedMessage = errors.New("Telegram 消息内容已同步")

type telegramStatusError struct{ code int }

func (e *telegramStatusError) Error() string { return fmt.Sprintf("Telegram HTTP %d", e.code) }
func telegramExcerpt(s string, limit int) string {
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

func (e *Engine) Telegram(ctx context.Context, ch model.AlertChannel, method string, body any, result any) error {
	return e.telegramRequest(ctx, ch, method, body, result, false)
}

func (e *Engine) telegramRequest(ctx context.Context, ch model.AlertChannel, method string, body, result any, allowRelayAck bool) error {
	base := configString(ch.Config, "api_base_url")
	private, _ := ch.Config["allow_private_net"].(bool)
	if base == "" {
		base = "https://api.telegram.org"
	} else {
		private = true
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/bot"+configString(ch.Config, "bot_token")+"/"+method, bytes.NewReader(data))
	if err != nil {
		return errors.New("Telegram 地址无效")
	}
	req.Header.Set("Content-Type", "application/json")
	r, err := e.httpClientFor(configString(ch.Config, "proxy_url"), private).Do(req)
	if err != nil {
		return errors.New("Telegram 请求失败")
	}
	defer r.Body.Close()
	if allowRelayAck && r.StatusCode >= http.StatusOK && r.StatusCode < http.StatusMultipleChoices {
		// 自建转发器可能仅返回 2xx。若返回了明确的失败回执，仍按失败重试。
		var ack struct {
			OK *bool `json:"ok"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&ack) == nil && ack.OK != nil && !*ack.OK {
			return errors.New("Telegram 投递未成功")
		}
		return nil
	}
	if r.StatusCode != 200 {
		if r.StatusCode == 400 {
			var v struct {
				Description string `json:"description"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&v)
			if method == "editMessageText" && strings.Contains(v.Description, "message is not modified") {
				return errUnchangedMessage
			}
			if method == "answerCallbackQuery" && strings.Contains(v.Description, "query is too old") {
				return nil
			}
		}
		return &telegramStatusError{r.StatusCode}
	}
	var payload struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&payload) != nil || !payload.OK {
		return errors.New("Telegram 响应无效")
	}
	if result != nil {
		return json.Unmarshal(payload.Result, result)
	}
	return nil
}

// sendTelegram 经相同的 Bot API 客户端投递普通通知。仅已启用的交互渠道需要保存消息编号。
func (e *Engine) sendTelegram(ctx context.Context, ch model.AlertChannel, env EventEnvelope) error {
	token := configString(ch.Config, "bot_token")
	chatID := configString(ch.Config, "chat_id")
	if token == "" || token == storage.SecretPlaceholder || chatID == "" {
		return errors.New("缺少 Telegram 渠道凭据或聊天编号")
	}
	if env.Incident == nil {
		return errors.New("缺少告警事件")
	}
	body := e.buildTelegramPayload(ch, chatID, env)
	return e.telegramRequest(ctx, ch, "sendMessage", body, nil, true)
}

func (e *Engine) buildTelegramPayload(ch model.AlertChannel, chatID string, env EventEnvelope) map[string]any {
	sigSecret := TelegramCallbackSecret(ch)

	var text string
	var buttons [][]map[string]any

	if env.Incident != nil {
		inc := env.Incident
		entityTokens := e.collectTelegramEntityTokens(inc.HostName, inc.TargetRef)

		var b strings.Builder
		b.WriteString(formatTelegramIncidentHeader(env.Type, inc) + "\n\n")
		b.WriteString(formatTelegramTargetMeta(inc, env.Type) + "\n")

		if body := formatTelegramRichBody(inc.Summary, entityTokens, 1600); body != "" {
			b.WriteString("\n" + wrapTelegramBlockquote(body) + "\n")
		}

		if sigSecret != "" && inc.State == model.IncidentStateFiring {
			expStr := strconv.FormatInt(e.nowUTC().Add(24*time.Hour).Unix(), 10)
			row := []map[string]any{
				{"text": "✅ 确认告警", "callback_data": SignCallbackDataForChat(sigSecret, chatID, "ack:"+inc.ID+":"+expStr)},
			}
			if inc.RuleID != "" && !strings.HasPrefix(inc.RuleID, "task_") {
				row = append(row, map[string]any{
					"text": "🔕 静默 1 小时", "callback_data": SignCallbackDataForChat(sigSecret, chatID, "sil:"+inc.RuleID+":"+expStr),
				})
			}
			buttons = [][]map[string]any{row}
		}

		if text == "" {
			if model.TelegramMentionKey() == "mention" && inc.State == model.IncidentStateFiring {
				if mention := configString(ch.Config, "mention"); mention != "" {
					b.WriteString("\n" + escapeHTML(mention) + "\n")
				}
			}
			b.WriteString(fmt.Sprintf("\n🆔 <code>%s</code>", escapeHTML(inc.ID)))
			text = strings.TrimSpace(b.String())
		}
	}
	body := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(buttons) > 0 {
		body["reply_markup"] = map[string]any{"inline_keyboard": buttons}
	}
	return body
}

// TelegramCallbackSecret 返回用于签名/验签 Telegram 内联回调数据的密钥（优先 hmac_secret，否则由 bot_token 派生）。
func TelegramCallbackSecret(ch model.AlertChannel) string {
	if ch.Config == nil {
		return ""
	}
	if s, ok := ch.Config["hmac_secret"].(string); ok && strings.TrimSpace(s) != "" && s != storage.SecretPlaceholder {
		return strings.TrimSpace(s)
	}
	if bt, ok := ch.Config["bot_token"].(string); ok && strings.TrimSpace(bt) != "" && bt != storage.SecretPlaceholder {
		sum := sha256.Sum256([]byte("hostmoon-tg-cb|" + bt))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

// SignCallbackDataForChat 将 chat_id 纳入 HMAC 输入，防止跨群/跨渠道重放内联按钮回调。
func SignCallbackDataForChat(secret, chatID, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	if c := strings.TrimSpace(chatID); c != "" {
		mac.Write([]byte(c))
		mac.Write([]byte("\n"))
	}
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))[:12]
	return payload + "|" + sig
}

// VerifyCallbackDataForChat 校验绑定 chat_id 的 Telegram 内联回调串 HMAC 签名并提取原始负载。
func VerifyCallbackDataForChat(secret, chatID, signed string) (string, bool) {
	if secret == "" {
		return "", false
	}
	idx := strings.LastIndex(signed, "|")
	if idx <= 0 || idx >= len(signed)-1 {
		return "", false
	}
	payload := signed[:idx]
	gotSig := signed[idx+1:]
	want := SignCallbackDataForChat(secret, chatID, payload)
	wantSig := want[strings.LastIndex(want, "|")+1:]
	return payload, hmac.Equal([]byte(gotSig), []byte(wantSig))
}
