package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"hostmoon/pkg/model"
)

// auditSize 只接收 JSON 类型和编码长度，不解码字符串，也不复制嵌套对象或二进制正文。
type auditSize struct {
	kind string
	size int
}

func (v *auditSize) UnmarshalJSON(raw []byte) error {
	v.size = len(raw)
	switch raw[0] {
	case '"':
		v.kind = "string"
		v.size -= 2
	case '{':
		v.kind = "object"
	case '[':
		v.kind = "array"
	case 'n':
		v.kind = "null"
	case 't', 'f':
		v.kind = "boolean"
	default:
		v.kind = "number"
	}
	return nil
}

// SanitizeAuditArgs 对所有大小的 MCP 参数使用同一份固定投影。未声明的字段（含敏感键、
// 自定义键名、数组和任意层级的嵌套值）全部丢弃，不再保留字符串前缀或错误正文。
func SanitizeAuditArgs(raw []byte, maxLen int) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var fields struct {
		Input, Command, Script, Content, Patch, Payload auditSize
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return truncateUTF8(fmt.Sprintf("args_bytes=%d invalid", len(raw)), maxLen)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "args_bytes=%d", len(raw))
	for _, field := range []struct {
		name  string
		value auditSize
	}{
		{"input", fields.Input}, {"command", fields.Command}, {"script", fields.Script},
		{"content", fields.Content},
		{"patch", fields.Patch}, {"payload", fields.Payload},
	} {
		if field.value.kind != "" {
			fmt.Fprintf(&b, " %s=%s(%dB)", field.name, field.value.kind, field.value.size)
		}
	}
	return truncateUTF8(b.String(), maxLen)
}

// auditIdentity 仅记录已注册动作、工具明确支持的业务 ID。自定义 ID 转为稳定摘要，
// 可关联同一对象的多次操作，不能借任意键名、未知动作或异常 ID 写入自由文本。
func auditIdentity(tool string, raw json.RawMessage) (string, string) {
	var args struct {
		Action       string `json:"action"`
		HostID       string `json:"host_id"`
		SourceHostID string `json:"source_host_id"`
		RunID        string `json:"run_id"`
		SessionID    string `json:"session_id"`
		TargetID     string `json:"target_id"`
		ID           string `json:"id"`
	}
	if err := decodeMCPArgs(raw, &args); err != nil {
		return "", ""
	}
	props := cachedToolProperties[tool]
	action := ""
	if prop, ok := props["action"].(map[string]any); ok {
		allowed, _ := prop["enum"].([]string)
		if slices.Contains(allowed, args.Action) {
			action = args.Action
		}
	}
	for _, candidate := range []struct{ key, value string }{
		{"host_id", args.HostID}, {"source_host_id", args.SourceHostID},
		{"run_id", args.RunID}, {"session_id", args.SessionID}, {"target_id", args.TargetID},
		{"id", args.ID},
	} {
		if candidate.value == "" || props[candidate.key] == nil || isSensitiveAuditKey(candidate.key) {
			continue
		}
		if model.ValidID(candidate.value) && candidate.key != "session_id" {
			return action, candidate.value
		}
		digest := sha256.Sum256([]byte(candidate.value))
		return action, fmt.Sprintf("%s#%x", candidate.key, digest[:10])
	}
	return action, ""
}

func isSensitiveAuditKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	switch lk {
	// hm:if network
	case "china_isp_targets", "target_addr":
		return true
	// hm:end
	case "address", "key", "eab_hmac", "hmac", "input", "command", "script", "content", "stdin", "data", "body":
		return true
	}
	for _, needle := range []string{
		"bot_token", "hmac_secret", "proxy_url", "password", "token", "secret",
		"key_pem", "private_key", "api_key", "access_key", "credential", "passphrase", "authorization",
	} {
		if strings.Contains(lk, needle) {
			return true
		}
	}
	return false
}
