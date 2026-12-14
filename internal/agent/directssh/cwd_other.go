//go:build !linux

package directssh

// readShellForegroundCWD 在非 Linux 平台返回空，由 titleRewriteWriter 拦截改写 shell 发出的 OSC 0/1/2/7 标题。
func readShellForegroundCWD(sess *ShellSession) string {
	return ""
}
