package nettrace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

const (
	// DefaultNextTraceAPIV4Endpoint 为官方 NextTrace API v4 GeoIP 固定接口（禁止用户自定义 URL 防 SSRF）。
	DefaultNextTraceAPIV4Endpoint = "https://api.nxtrace.org/v4/ipGeo"
	// settingKeyNetTraceAPIV4Token 为独立密文存储键，避免任何明文或密文混入常规配置结构对外输出。
	settingKeyNetTraceAPIV4Token = "net_trace_api_v4_token_enc"
)

// maskTokenHint 生成不泄露密钥内容的脱敏提示字符串。
func maskTokenHint(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if len(token) >= 12 {
		return "****" + token[len(token)-4:]
	}
	return "已配置"
}

// redactSecret 清除日志或报错文本中可能回显的敏感令牌。
func redactSecret(s, secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[REDACTED]")
}

func validateAPIV4Token(token string) error {
	if token == "" {
		return nil
	}
	if len(token) > 512 {
		return errors.New("NextTrace API v4 Token 长度超过上限（最多 512 字符）")
	}
	for _, r := range token {
		if r < 0x21 || r > 0x7e {
			return errors.New("NextTrace API v4 Token 包含非法空白或控制字符")
		}
	}
	return nil
}

func (m *Manager) getAPIV4Token() string {
	if m.meta == nil {
		return ""
	}
	tok, err := m.meta.GetSealedSetting(settingKeyNetTraceAPIV4Token)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(tok)
}

// InspectHostNextTrace 直接基于 Agent 上报的内置能力汇报该节点路由追踪就绪状态，无需安装或探测外部二进制。
func (m *Manager) InspectHostNextTrace(_ context.Context, host model.Host) model.NextTraceNodeStatus {
	osLabel := strings.TrimSpace(host.Capabilities.Distro)
	if osLabel == "" {
		osLabel = strings.TrimSpace(host.Capabilities.OS)
	}
	st := model.NextTraceNodeStatus{
		HostID:     host.ID,
		HostName:   host.Name,
		OS:         osLabel,
		Arch:       strings.TrimSpace(host.Capabilities.Arch),
		SupportsV4: true, // API v4 GeoIP 统一由控制面批量调用
	}
	if m.exec == nil || !m.exec.IsOnline(host.ID) {
		st.Online = false
		return st
	}
	st.Online = true

	v4 := strings.TrimSpace(host.Capabilities.TraceV4Backend)
	v6 := strings.TrimSpace(host.Capabilities.TraceV6Backend)
	if v4 == "" && v6 == "" {
		st.Installed = false
		st.Error = "请先升级 Agent 以启用内置路由追踪"
		return st
	}
	v4OK := v4 != "" && v4 != "unsupported"
	v6OK := v6 != "" && v6 != "unsupported"
	st.Path = "builtin"
	switch {
	case v4OK && v6OK:
		st.Version = fmt.Sprintf("内置 (v4: %s · v6: %s)", v4, v6)
	case v4OK:
		st.Version = fmt.Sprintf("内置 (v4: %s · v6 不支持)", v4)
	case v6OK:
		st.Version = fmt.Sprintf("内置 (v4 不支持 · v6: %s)", v6)
	default:
		st.Version = "内置 (当前节点不支持)"
		st.Error = "此节点系统环境不支持内置 TCP 路由追踪"
	}
	// 同步检查节点策略：若已禁用 net_probe 模块（如 ops-lite），诚实标为不可执行而非就绪
	if host.Profile == model.ProfileOpsLite || (host.Profile != "" && !host.Modules.NetProbe) {
		st.Installed = false
		st.Error = "该节点已禁用网络探测模块（net_probe）"
		return st
	}
	st.Installed = v4OK || v6OK
	return st
}

// InspectHostsNextTrace 读取多个节点的内置路由追踪就绪状态（保持输入顺序）。
func (m *Manager) InspectHostsNextTrace(ctx context.Context, hosts []model.Host) []model.NextTraceNodeStatus {
	out := make([]model.NextTraceNodeStatus, len(hosts))
	for i, h := range hosts {
		out[i] = m.InspectHostNextTrace(ctx, h)
	}
	return out
}

// TestAPIV4Token 校验 NextTrace API v4 Token 有效性并读取剩余配额信息。
// candidateToken 为空或占位符时自动使用 Vault 中已加密保存的 Token。
func (m *Manager) TestAPIV4Token(ctx context.Context, candidateToken string) (model.NextTraceV4TestResult, error) {
	tok := strings.TrimSpace(candidateToken)
	if tok == "" || tok == storage.SecretPlaceholder {
		tok = m.getAPIV4Token()
	}
	if tok == "" {
		return model.NextTraceV4TestResult{
			OK:      false,
			Message: "尚未填写或保存 NextTrace API v4 Token",
		}, errors.New("尚未填写或保存 NextTrace API v4 Token")
	}
	if err := validateAPIV4Token(tok); err != nil {
		return model.NextTraceV4TestResult{
			OK:      false,
			Message: err.Error(),
		}, err
	}

	endpoint := strings.TrimSpace(m.v4Endpoint)
	if endpoint == "" {
		endpoint = DefaultNextTraceAPIV4Endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return model.NextTraceV4TestResult{OK: false, Message: "无效的 API v4 端点"}, err
	}
	q := u.Query()
	q.Set("ip", "1.1.1.1")
	u.RawQuery = q.Encode()

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return model.NextTraceV4TestResult{OK: false, Message: redactSecret(err.Error(), tok)}, err
	}
	httpReq.Header.Set("X-NextTrace-Token", tok)
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "HostMoon-NetTrace/1.0")

	client := m.httpClient
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Second,
			// 禁止跨站重定向跟随，防止 X-NextTrace-Token 请求头泄露给非官方主机
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	start := time.Now()
	resp, err := client.Do(httpReq)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		msg := fmt.Sprintf("请求 NextTrace API v4 失败: %s", redactSecret(err.Error(), tok))
		return model.NextTraceV4TestResult{
			OK:        false,
			LatencyMs: latencyMs,
			Message:   msg,
		}, errors.New(msg)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	out := model.NextTraceV4TestResult{
		StatusCode:  resp.StatusCode,
		LatencyMs:   latencyMs,
		Remaining:   strings.TrimSpace(resp.Header.Get("X-NextTrace-Quota-Remaining")),
		ExpiresAt:   strings.TrimSpace(resp.Header.Get("X-NextTrace-Quota-Expires-At")),
		QuotaSource: strings.TrimSpace(resp.Header.Get("X-NextTrace-Quota-Source")),
	}

	if resp.StatusCode == http.StatusOK {
		var sample struct {
			IP        string `json:"ip"`
			Country   string `json:"country"`
			CountryEn string `json:"country_en"`
			City      string `json:"city"`
			Isp       string `json:"isp"`
			Owner     string `json:"owner"`
			Asnumber  any    `json:"asnumber"`
		}
		if uerr := json.Unmarshal(body, &sample); uerr != nil ||
			(strings.TrimSpace(sample.IP) != "" && strings.TrimSpace(sample.IP) != "1.1.1.1") ||
			(sample.IP == "" && sample.Country == "" && sample.CountryEn == "" && sample.Owner == "" && sample.Isp == "") {
			out.OK = false
			out.Message = "API v4 返回了非预期的响应内容（非有效 GeoIP JSON）"
			return out, errors.New(out.Message)
		}
		parts := make([]string, 0, 3)
		if s := strings.TrimSpace(sample.Country); s != "" {
			parts = append(parts, s)
		} else if s := strings.TrimSpace(sample.CountryEn); s != "" {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(sample.Owner); s != "" {
			parts = append(parts, s)
		} else if s := strings.TrimSpace(sample.Isp); s != "" {
			parts = append(parts, s)
		}
		var asnStr string
		switch v := sample.Asnumber.(type) {
		case string:
			asnStr = strings.TrimSpace(v)
		case float64:
			if v > 0 {
				asnStr = strconv.FormatInt(int64(v), 10)
			}
		}
		if asnStr != "" {
			parts = append(parts, "AS"+strings.TrimPrefix(strings.ToUpper(asnStr), "AS"))
		}
		out.SampleLocation = strings.Join(parts, " · ")
		out.OK = true
		if out.Remaining != "" {
			out.Message = fmt.Sprintf("API v4 验证通过（剩余配额 %s）", out.Remaining)
		} else {
			out.Message = "API v4 验证通过"
		}
		return out, nil
	}

	var apiErr struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	errMsg := ""
	if json.Unmarshal(body, &apiErr) == nil {
		errMsg = strings.TrimSpace(apiErr.Error.Message)
		if errMsg == "" {
			errMsg = strings.TrimSpace(apiErr.Message)
		}
	}
	errMsg = redactSecret(errMsg, tok)

	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if errMsg != "" {
			out.Message = fmt.Sprintf("Token 鉴权失败 (HTTP %d): %s", resp.StatusCode, errMsg)
		} else {
			out.Message = fmt.Sprintf("Token 无效或已过期 (HTTP %d)", resp.StatusCode)
		}
	case http.StatusTooManyRequests:
		if errMsg != "" {
			out.Message = fmt.Sprintf("API v4 配额已用尽或触发限流 (HTTP 429): %s", errMsg)
		} else {
			out.Message = "API v4 配额已用尽或触发限流 (HTTP 429)"
		}
	default:
		if errMsg != "" {
			out.Message = fmt.Sprintf("API v4 返回异常 HTTP %d: %s", resp.StatusCode, errMsg)
		} else {
			out.Message = fmt.Sprintf("API v4 返回异常 HTTP %d", resp.StatusCode)
		}
	}
	return out, errors.New(out.Message)
}
