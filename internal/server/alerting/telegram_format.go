package alerting

import (
	"fmt"
	"html"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"hostmoon/pkg/model"
)

var (
	reLeadingIncidentID = regexp.MustCompile(`^inc_[A-Za-z0-9_]+\s*[|｜:：\-—]\s*`)
	reInlineCode        = regexp.MustCompile("`([^`\n]{1,120})`")
	reInlineBold        = regexp.MustCompile(`\*\*([^\*\n]{1,160})\*\*`)
	reMarkdownHdr       = regexp.MustCompile(`^#{1,4}\s+(.+)$`)
	reBracketHdr        = regexp.MustCompile(`^【([^】]{1,24})】\s*(.*)$`)
	reBulletItem        = regexp.MustCompile(`^(?:[-*•▪▸]|(\d+)[.、)])\s+(.+)$`)
)

// collectTelegramEntityTokens 收集当前集群所有节点名称及其常用简称、以及事件目标名，
// 按长度降序去重，用于在 Telegram 富文本中把节点/目标名称自动渲染为 <code> 胶囊块以与正文区分。
func (e *Engine) collectTelegramEntityTokens(extra ...string) []string {
	set := make(map[string]struct{})
	addToken := func(s string) {
		s = strings.TrimSpace(s)
		if len([]rune(s)) < 2 || len(s) > 96 {
			return
		}
		// 跳过纯数字或过泛单词
		allDigits := true
		for _, r := range s {
			if !unicode.IsDigit(r) && r != '.' && r != ':' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return
		}
		set[s] = struct{}{}
	}

	addHostAliases := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		addToken(name)
		// 形式 1: "🇭🇰Alibaba > HKG" / "🇺🇸Oracle > SJC.ARM" -> 取 ">" 后段 "HKG"、"SJC.ARM"
		if idx := strings.LastIndex(name, ">"); idx >= 0 && idx+1 < len(name) {
			suffix := strings.TrimSpace(name[idx+1:])
			addToken(suffix)
		}
		// 形式 2: "[Home]Application-Service" -> 去前缀得 "Application-Service"
		if strings.HasPrefix(name, "[") {
			if idx := strings.Index(name, "]"); idx >= 0 && idx+1 < len(name) {
				suffix := strings.TrimSpace(name[idx+1:])
				addToken(suffix)
			}
		}
	}

	for _, ex := range extra {
		addHostAliases(ex)
	}
	if e != nil && e.meta != nil {
		if hosts, err := e.meta.ListHosts(); err == nil {
			for _, h := range hosts {
				addHostAliases(h.Name)
				if h.Capabilities.Hostname != "" {
					addToken(h.Capabilities.Hostname)
				}
			}
		}
	}

	tokens := make([]string, 0, len(set))
	for tok := range set {
		tokens = append(tokens, tok)
	}
	sort.Slice(tokens, func(i, j int) bool {
		if len(tokens[i]) != len(tokens[j]) {
			return len(tokens[i]) > len(tokens[j])
		}
		return tokens[i] < tokens[j]
	})
	return tokens
}

func isASCIIIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.'
}

// highlightEntityTokensInEscapedHTML 在已 HTML 转义的纯文本片段中将节点/目标名包裹为 <code>...</code>。
// 对纯 ASCII token 施加单词边界检查，避免误匹配英文单词内部片段。
func highlightEntityTokensInEscapedHTML(escaped string, escapedTokens []struct {
	escaped string
	ascii   bool
}) string {
	if escaped == "" || len(escapedTokens) == 0 {
		return escaped
	}
	var out strings.Builder
	out.Grow(len(escaped) + 32)
	for i := 0; i < len(escaped); {
		matched := false
		for _, tk := range escapedTokens {
			n := len(tk.escaped)
			if n == 0 || i+n > len(escaped) {
				continue
			}
			if escaped[i:i+n] != tk.escaped {
				continue
			}
			if tk.ascii {
				if i > 0 && isASCIIIdentByte(escaped[i-1]) {
					continue
				}
				if i+n < len(escaped) && isASCIIIdentByte(escaped[i+n]) {
					continue
				}
			}
			out.WriteString("<code>")
			out.WriteString(tk.escaped)
			out.WriteString("</code>")
			i += n
			matched = true
			break
		}
		if !matched {
			out.WriteByte(escaped[i])
			i++
		}
	}
	return out.String()
}

func prepareEscapedTokens(tokens []string) []struct {
	escaped string
	ascii   bool
} {
	out := make([]struct {
		escaped string
		ascii   bool
	}, 0, len(tokens))
	for _, t := range tokens {
		et := html.EscapeString(t)
		isASCII := true
		for i := 0; i < len(t); i++ {
			if t[i] >= 128 {
				isASCII = false
				break
			}
		}
		out = append(out, struct {
			escaped string
			ascii   bool
		}{escaped: et, ascii: isASCII})
	}
	return out
}

// renderTelegramInlineRich 将单行原始文本安全渲染为 Telegram HTML：
// 支持行内 `code`、**bold** 以及自动把集群节点与目标名渲染为 <code> 胶囊块。
func renderTelegramInlineRich(raw string, tokens []struct {
	escaped string
	ascii   bool
}) string {
	// 先按 `code` 拆分，保护已显式标注的代码片段不被重复包裹
	codeMatches := reInlineCode.FindAllStringSubmatchIndex(raw, -1)
	if len(codeMatches) == 0 {
		return renderBoldAndEntities(raw, tokens)
	}
	var b strings.Builder
	last := 0
	for _, m := range codeMatches {
		if m[0] > last {
			b.WriteString(renderBoldAndEntities(raw[last:m[0]], tokens))
		}
		codeInner := strings.TrimSpace(raw[m[2]:m[3]])
		b.WriteString("<code>")
		b.WriteString(html.EscapeString(codeInner))
		b.WriteString("</code>")
		last = m[1]
	}
	if last < len(raw) {
		b.WriteString(renderBoldAndEntities(raw[last:], tokens))
	}
	return b.String()
}

func renderBoldAndEntities(raw string, tokens []struct {
	escaped string
	ascii   bool
}) string {
	boldMatches := reInlineBold.FindAllStringSubmatchIndex(raw, -1)
	if len(boldMatches) == 0 {
		return highlightEntityTokensInEscapedHTML(html.EscapeString(raw), tokens)
	}
	var b strings.Builder
	last := 0
	for _, m := range boldMatches {
		if m[0] > last {
			b.WriteString(highlightEntityTokensInEscapedHTML(html.EscapeString(raw[last:m[0]]), tokens))
		}
		b.WriteString("<b>")
		b.WriteString(highlightEntityTokensInEscapedHTML(html.EscapeString(raw[m[2]:m[3]]), tokens))
		b.WriteString("</b>")
		last = m[1]
	}
	if last < len(raw) {
		b.WriteString(highlightEntityTokensInEscapedHTML(html.EscapeString(raw[last:]), tokens))
	}
	return b.String()
}

// splitDenseParagraph 若上游报告是一整段无换行的长文本，按常见语义过渡词拆分为易读段落。
func splitDenseParagraph(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rawLines := strings.Split(text, "\n")
	if len(rawLines) > 1 {
		return rawLines
	}
	return strings.Split(text, "\n")
}

// formatTelegramRichBody 将告警摘要格式化为层次清晰、节点高亮的 Telegram HTML 正文。
func formatTelegramRichBody(raw string, entityTokens []string, maxRunes int) string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return ""
	}
	cleaned = reLeadingIncidentID.ReplaceAllString(cleaned, "")
	cleaned = telegramExcerpt(cleaned, maxRunes)
	tokens := prepareEscapedTokens(entityTokens)

	lines := splitDenseParagraph(cleaned)
	var rendered []string

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			if len(rendered) > 0 && rendered[len(rendered)-1] != "" {
				rendered = append(rendered, "")
			}
			continue
		}

		// 1. Markdown 标题 (### 标题)
		if m := reMarkdownHdr.FindStringSubmatch(line); len(m) == 2 {
			if len(rendered) > 0 && rendered[len(rendered)-1] != "" {
				rendered = append(rendered, "")
			}
			rendered = append(rendered, "<b>▸ "+highlightEntityTokensInEscapedHTML(html.EscapeString(strings.TrimSpace(m[1])), tokens)+"</b>")
			continue
		}

		// 2. 【小节标题】正文
		if m := reBracketHdr.FindStringSubmatch(line); len(m) == 3 {
			if len(rendered) > 0 && rendered[len(rendered)-1] != "" {
				rendered = append(rendered, "")
			}
			title := html.EscapeString(strings.TrimSpace(m[1]))
			rest := strings.TrimSpace(m[2])
			if rest != "" {
				rendered = append(rendered, "<b>▸ "+title+"</b>\n"+renderTelegramInlineRich(rest, tokens))
			} else {
				rendered = append(rendered, "<b>▸ "+title+"</b>")
			}
			continue
		}

		// 4. 列表项 (- / • / 1.)
		if m := reBulletItem.FindStringSubmatch(line); len(m) == 3 {
			prefix := "▪ "
			if m[1] != "" {
				prefix = m[1] + ". "
			}
			rendered = append(rendered, prefix+renderTelegramInlineRich(strings.TrimSpace(m[2]), tokens))
			continue
		}

		rendered = append(rendered, renderTelegramInlineRich(line, tokens))
	}

	return strings.TrimSpace(strings.Join(rendered, "\n"))
}

func formatTelegramSeverityBadge(sev string) string {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return "🔴 严重"
	case "warning":
		return "🟠 警告"
	case "info":
		return "🔵 提示"
	default:
		if sev == "" {
			return "⚪ 常规"
		}
		return "⚪ " + escapeHTML(sev)
	}
}

func formatTelegramStateLabel(state string) string {
	switch state {
	case model.IncidentStatePending:
		return "待确认"
	case model.IncidentStateFiring:
		return "触发中"
	case model.IncidentStateResolved:
		return "已恢复"
	case model.IncidentStateNotified:
		return "已通知"
	default:
		if state == "" {
			return "处理中"
		}
		return escapeHTML(state)
	}
}

func formatTelegramRuleKindLabel(kind model.AlertRuleKind) string {
	switch kind {
	case model.AlertHostOffline:
		return "主机离线"
	case model.AlertInboundAnomaly:
		return "入站带宽异常"
	case model.AlertCPUPct:
		return "CPU 使用率"
	case model.AlertMemPct:
		return "内存使用率"
	case model.AlertDiskPct:
		return "磁盘使用率"
	case model.AlertBillingQuota:
		return "账单流量配额"
	// hm:if network
	case model.AlertNetLoss:
		return "网络丢包率"
	case model.AlertNetLatency:
		return "网络延迟"
	case model.AlertNetJitter:
		return "网络抖动"
	case model.AlertNetLossRise:
		return "网络丢包上升"
	case model.AlertNetRouteChange:
		return "路由变动"
	case model.AlertNetHealthDegraded:
		return "网络性能降级"
	// hm:end
	case model.AlertCertExpiring:
		return "证书即将到期"
	default:
		return ""
	}
}

func formatTelegramTargetRef(inc *model.AlertIncident) string {
	if inc == nil {
		return ""
	}
	targetRef := strings.TrimSpace(inc.TargetRef)
	// hm:if network
	if inc.RuleKind == model.AlertNetHealthDegraded && strings.HasPrefix(targetRef, netHealthRefPrefix) {
		return parseNetHealthLabelFromIncident(inc, targetRef)
	}
	// hm:end
	return targetRef
}

func formatTelegramIncidentHeader(envType string, inc *model.AlertIncident) string {
	title := strings.TrimSpace(inc.RuleName)
	if title == "" {
		title = formatTelegramRuleKindLabel(inc.RuleKind)
	}
	sev := strings.ToLower(strings.TrimSpace(inc.Severity))

	switch inc.State {
	case model.IncidentStateResolved:
		return fmt.Sprintf("✅ <b>告警恢复</b> · %s", escapeHTML(title))
	case model.IncidentStateNotified:
		return fmt.Sprintf("ℹ️ <b>运维通知</b> · %s", escapeHTML(title))
	default:
		switch sev {
		case "critical":
			return fmt.Sprintf("🚨 <b>严重告警</b> · %s", escapeHTML(title))
		case "warning":
			return fmt.Sprintf("⚠️ <b>异常警告</b> · %s", escapeHTML(title))
		default:
			return fmt.Sprintf("🔔 <b>运行提醒</b> · %s", escapeHTML(title))
		}
	}
}

func wrapTelegramBlockquote(htmlBody string) string {
	htmlBody = strings.TrimSpace(htmlBody)
	if htmlBody == "" {
		return ""
	}
	// 超长正文使用可折叠 blockquote，保证首屏清爽又保留完整排查细节
	if len([]rune(htmlBody)) > 900 || strings.Count(htmlBody, "\n") > 14 {
		return "<blockquote expandable>" + htmlBody + "</blockquote>"
	}
	return "<blockquote>" + htmlBody + "</blockquote>"
}

func isTrivialTargetRef(ref string) bool {
	switch strings.ToLower(strings.TrimSpace(ref)) {
	case "", "cpu", "mem", "memory", "disk", "billing", "inbound", "offline", "host":
		return true
	default:
		return false
	}
}

// formatTelegramTargetMeta 渲染醒目的目标节点 / 探测目标胶囊与级别状态元信息行。
func formatTelegramTargetMeta(inc *model.AlertIncident, envType string) string {
	var lines []string
	hostLabel := strings.TrimSpace(inc.HostName)
	if hostLabel == "" && strings.TrimSpace(inc.HostID) != "" {
		hostLabel = strings.TrimSpace(inc.HostID)
	}
	if hostLabel != "" {
		lines = append(lines, fmt.Sprintf("🖥 <b>目标节点</b>  <code>%s</code>", escapeHTML(hostLabel)))
	}
	targetRef := strings.TrimSpace(inc.TargetRef)
	if !isTrivialTargetRef(targetRef) && targetRef != hostLabel && targetRef != inc.HostID && !strings.HasPrefix(targetRef, "host_") {
		dispRef := formatTelegramTargetRef(inc)
		lines = append(lines, fmt.Sprintf("🎯 <b>关联目标</b>  <code>%s</code>", escapeHTML(dispRef)))
	}
	status := "  ·  <b>状态</b>  " + formatTelegramStateLabel(inc.State)
	lines = append(lines, "📌 <b>级别</b>  "+formatTelegramSeverityBadge(inc.Severity)+status)
	return strings.Join(lines, "\n")
}
