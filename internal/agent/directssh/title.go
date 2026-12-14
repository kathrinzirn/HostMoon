package directssh

import (
	"bytes"
	"io"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxDisplayNameRunes = 80
	maxPathSuffixRunes  = 44
	maxOSCPayloadBytes  = 512
)

// sanitizeDisplayName 清洗用于终端标题的节点显示名称，严格剥离全部 C0/C1 控制字符，杜绝 ANSI 逃逸序列注入。
func sanitizeDisplayName(raw string) string {
	return sanitizeTitleSegment(raw, maxDisplayNameRunes)
}

func sanitizeTitleSegment(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	lastSpace := false
	for _, r := range raw {
		// 拦截全部 C0 (0x00-0x1F)、DEL (0x7F)、C1 (0x80-0x9F) 及非法替换符
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == utf8.RuneError {
			continue
		}
		if r == ' ' || r == '\t' {
			if b.Len() == 0 || lastSpace {
				continue
			}
			b.WriteByte(' ')
			lastSpace = true
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	s := strings.TrimSpace(b.String())
	if maxRunes > 0 {
		s = truncateRunes(s, maxRunes)
	}
	return s
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	rs := []rune(s)
	if maxRunes <= 1 {
		return string(rs[:maxRunes])
	}
	return string(rs[:maxRunes-1]) + "…"
}

// formatShortPath 将当前工作目录折叠家目录为 ~ 并在过长时智能省略中间层级，保持标题栏清晰紧凑。
func formatShortPath(cwd, homeDir string) string {
	p := sanitizeTitleSegment(cwd, 256)
	if p == "" {
		return ""
	}
	home := strings.TrimRight(sanitizeTitleSegment(homeDir, 256), "/")
	if home != "" && home != "/" {
		if p == home {
			p = "~"
		} else if strings.HasPrefix(p, home+"/") {
			p = "~" + p[len(home):]
		}
	}
	if utf8.RuneCountInString(p) <= maxPathSuffixRunes {
		return p
	}
	// 对深层绝对/家目录路径保留前缀与末尾两段，如 /var/…/hostmoon/data 或 ~/…/app/src
	prefix := ""
	rest := p
	if strings.HasPrefix(rest, "~/") {
		prefix = "~/"
		rest = rest[2:]
	} else if strings.HasPrefix(rest, "/") {
		prefix = "/"
		rest = rest[1:]
	}
	parts := strings.Split(rest, "/")
	if len(parts) >= 3 {
		tail := parts[len(parts)-2] + "/" + parts[len(parts)-1]
		candidate := prefix + "…/" + tail
		if utf8.RuneCountInString(candidate) <= maxPathSuffixRunes {
			return candidate
		}
		tail1 := parts[len(parts)-1]
		candidate1 := prefix + "…/" + tail1
		if utf8.RuneCountInString(candidate1) <= maxPathSuffixRunes {
			return candidate1
		}
	}
	return truncateRunes(p, maxPathSuffixRunes)
}

func formatTerminalTitle(displayName, suffix string) string {
	name := sanitizeDisplayName(displayName)
	if name == "" {
		return ""
	}
	suf := sanitizeTitleSegment(suffix, maxPathSuffixRunes)
	if suf == "" {
		return name
	}
	return name + " · " + suf
}

// extractShellTitleSuffix 从远端 shell 常见 OSC 0/2 标题中剥离 user@hostname，保留干净目录或应用上下文。
func extractShellTitleSuffix(rawTitle, homeDir string) string {
	s := sanitizeTitleSegment(rawTitle, 256)
	if s == "" {
		return ""
	}
	// 1. 裸路径形式（如 "~", "~/projects", "/opt/hostmoon"）
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "/") {
		return formatShortPath(s, homeDir)
	}
	// 2. 标准 Bash/Zsh 标题形式："user@host: /path"、"user@host:/path"、"(chroot)user@host: ~"
	if atIdx := strings.IndexByte(s, '@'); atIdx > 0 {
		afterAt := s[atIdx+1:]
		if colonIdx := strings.IndexByte(afterAt, ':'); colonIdx > 0 {
			hostPart := strings.TrimSpace(afterAt[:colonIdx])
			pathPart := strings.TrimSpace(afterAt[colonIdx+1:])
			// 确认 @ 与 : 之间像主机名（无空格），避免误拆含 @ 的普通应用标题
			if hostPart != "" && !strings.ContainsAny(hostPart, " \t/") {
				if pathPart == "" {
					return ""
				}
				if pathPart == "~" || strings.HasPrefix(pathPart, "~/") || strings.HasPrefix(pathPart, "/") {
					return formatShortPath(pathPart, homeDir)
				}
				return sanitizeTitleSegment(pathPart, maxPathSuffixRunes)
			}
		} else if !strings.ContainsAny(s, " \t/") {
			// 纯 "root@hostname" 无路径，直接省略以免露出内部主机名
			return ""
		}
	}
	// 3. 应用程序自定义标题（如 "nginx.conf - VIM"），保留上下文并附在节点名之后
	return sanitizeTitleSegment(s, maxPathSuffixRunes)
}

// extractOSC7Path 解析标准 OSC 7 (file://hostname/path) 中的工作目录路径。
func extractOSC7Path(payload string) string {
	s := strings.TrimSpace(payload)
	if !strings.HasPrefix(strings.ToLower(s), "file://") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Path == "" {
		return ""
	}
	if decoded, uerr := url.PathUnescape(u.Path); uerr == nil && decoded != "" {
		return decoded
	}
	return u.Path
}

type oscParseState uint8

const (
	oscStateNormal oscParseState = iota
	oscStateESC
	oscStateCode
	oscStatePayload
	oscStatePayloadESC
)

// titleRewriteWriter 包装交互 PTY 到 SSH Channel 的输出流：
// - 线程安全序列化全部写操作，支持后端定时/回车触发推送最新工作目录标题；
// - 流式拦截并改写远端 shell 发出的 OSC 0/1/2/7 标题，保证终端窗口与标签页始终呈现「节点名 · 当前目录」；
// - 严禁用于 SFTP 等纯二进制子系统通道。
type titleRewriteWriter struct {
	mu          sync.Mutex
	dst         io.Writer
	displayName string
	homeDir     string

	state      oscParseState
	codeBuf    []byte
	payloadBuf []byte

	lastCWD   string
	lastTitle string
}

func newTitleRewriteWriter(dst io.Writer, displayName, homeDir string) *titleRewriteWriter {
	return &titleRewriteWriter{
		dst:         dst,
		displayName: sanitizeDisplayName(displayName),
		homeDir:     strings.TrimRight(sanitizeTitleSegment(homeDir, 256), "/"),
	}
}

// EmitInitial 在交互 shell 建连瞬间发送初始 OSC 0 窗口标题，立即覆盖终端默认的 "ssh hm_token@ip"。
func (w *titleRewriteWriter) EmitInitial(initialCWD string) {
	if w == nil || w.displayName == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	suffix := formatShortPath(initialCWD, w.homeDir)
	if suffix == "" {
		suffix = "~"
	} else {
		w.lastCWD = initialCWD
	}
	title := formatTerminalTitle(w.displayName, suffix)
	if title == "" {
		return
	}
	w.lastTitle = title
	_, _ = w.dst.Write(buildOSCSequence("0", title))
}

// UpdateCWD 在检测到 shell 前台工作目录变化时向终端推送更新后的「节点名 · 当前目录」OSC 0 标题。
// 若目录未变化则静默跳过，避免覆盖 vim/htop 等应用设置的上下文标题。
func (w *titleRewriteWriter) UpdateCWD(cwd string) {
	if w == nil || w.displayName == "" || cwd == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if cwd == w.lastCWD {
		return
	}
	w.lastCWD = cwd
	shortPath := formatShortPath(cwd, w.homeDir)
	title := formatTerminalTitle(w.displayName, shortPath)
	if title == "" || title == w.lastTitle {
		return
	}
	w.lastTitle = title
	_, _ = w.dst.Write(buildOSCSequence("0", title))
}

func buildOSCSequence(code, title string) []byte {
	var b bytes.Buffer
	b.Grow(len(code) + len(title) + 4)
	b.WriteString("\x1b]")
	b.WriteString(code)
	b.WriteByte(';')
	b.WriteString(title)
	b.WriteByte('\x07')
	return b.Bytes()
}

// Write 透传 PTY 字节流并就地改写 OSC 0/1/2/7 标题，完整处理任意分块切分边界。
func (w *titleRewriteWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.displayName == "" {
		return w.dst.Write(p)
	}

	var out bytes.Buffer
	out.Grow(len(p) + 32)

	for _, b := range p {
		switch w.state {
		case oscStateNormal:
			if b == 0x1b {
				w.state = oscStateESC
			} else {
				out.WriteByte(b)
			}

		case oscStateESC:
			if b == ']' {
				w.state = oscStateCode
				w.codeBuf = w.codeBuf[:0]
				w.payloadBuf = w.payloadBuf[:0]
			} else if b == 0x1b {
				out.WriteByte(0x1b)
				// 保持 oscStateESC 等待后续字节
			} else {
				out.WriteByte(0x1b)
				out.WriteByte(b)
				w.state = oscStateNormal
			}

		case oscStateCode:
			if b >= '0' && b <= '9' && len(w.codeBuf) < 4 {
				w.codeBuf = append(w.codeBuf, b)
			} else if b == ';' {
				code := string(w.codeBuf)
				if code == "0" || code == "1" || code == "2" || code == "7" {
					w.state = oscStatePayload
					w.payloadBuf = w.payloadBuf[:0]
				} else {
					out.WriteString("\x1b]")
					out.Write(w.codeBuf)
					out.WriteByte(';')
					w.codeBuf = w.codeBuf[:0]
					w.state = oscStateNormal
				}
			} else {
				out.WriteString("\x1b]")
				out.Write(w.codeBuf)
				w.codeBuf = w.codeBuf[:0]
				if b == 0x1b {
					w.state = oscStateESC
				} else {
					out.WriteByte(b)
					w.state = oscStateNormal
				}
			}

		case oscStatePayload:
			if b == 0x07 {
				w.emitRewrittenOSC(&out)
				w.state = oscStateNormal
			} else if b == 0x1b {
				w.state = oscStatePayloadESC
			} else {
				if len(w.payloadBuf) >= maxOSCPayloadBytes {
					// 超出安全缓冲上限：原样放行避免内存放大或吞字
					out.WriteString("\x1b]")
					out.Write(w.codeBuf)
					out.WriteByte(';')
					out.Write(w.payloadBuf)
					out.WriteByte(b)
					w.codeBuf = w.codeBuf[:0]
					w.payloadBuf = w.payloadBuf[:0]
					w.state = oscStateNormal
				} else {
					w.payloadBuf = append(w.payloadBuf, b)
				}
			}

		case oscStatePayloadESC:
			if b == '\\' {
				w.emitRewrittenOSC(&out)
				w.state = oscStateNormal
			} else {
				// 非 ST 终止符：原样输出未完结序列，再处理刚才的 ESC 与当前字节
				out.WriteString("\x1b]")
				out.Write(w.codeBuf)
				out.WriteByte(';')
				out.Write(w.payloadBuf)
				w.codeBuf = w.codeBuf[:0]
				w.payloadBuf = w.payloadBuf[:0]
				if b == ']' {
					w.state = oscStateCode
				} else if b == 0x1b {
					out.WriteByte(0x1b)
					w.state = oscStateESC
				} else {
					out.WriteByte(0x1b)
					out.WriteByte(b)
					w.state = oscStateNormal
				}
			}
		}
	}

	if out.Len() > 0 {
		if _, err := w.dst.Write(out.Bytes()); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (w *titleRewriteWriter) emitRewrittenOSC(out *bytes.Buffer) {
	code := string(w.codeBuf)
	payload := string(w.payloadBuf)
	w.codeBuf = w.codeBuf[:0]
	w.payloadBuf = w.payloadBuf[:0]

	if code == "7" {
		// 保留原 OSC 7（让终端原生记录工作目录），并同步发一条 OSC 0 更新「节点名 · 当前目录」
		out.WriteString("\x1b]7;")
		out.WriteString(payload)
		out.WriteByte('\x07')
		if p := extractOSC7Path(payload); p != "" {
			w.lastCWD = p
			title := formatTerminalTitle(w.displayName, formatShortPath(p, w.homeDir))
			if title != "" {
				w.lastTitle = title
				out.Write(buildOSCSequence("0", title))
			}
		}
		return
	}

	// OSC 0 / 1 / 2：提取当前目录或应用上下文并统一带上干净节点名称
	suffix := extractShellTitleSuffix(payload, w.homeDir)
	title := formatTerminalTitle(w.displayName, suffix)
	if title == "" {
		return
	}
	outCode := "0"
	if code == "1" {
		outCode = "1"
	} else {
		w.lastTitle = title
	}
	out.Write(buildOSCSequence(outCode, title))
}

// newlineHintWriter 在客户端输入流检测到回车时非阻塞通知后台刷新 PTY 当前目录，零额外缓冲开销。
type newlineHintWriter struct {
	dst    io.Writer
	hintCh chan<- struct{}
}

func (n *newlineHintWriter) Write(p []byte) (int, error) {
	written, err := n.dst.Write(p)
	if written > 0 && n.hintCh != nil && bytes.ContainsAny(p[:written], "\r\n") {
		select {
		case n.hintCh <- struct{}{}:
		default:
		}
	}
	return written, err
}
