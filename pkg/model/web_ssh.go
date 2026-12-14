package model

// ShouldEnableWebSSH 返回是否启用内置 WebSSH（含集成 SFTP）（未显式设置时默认 true）。
func (s DirectSSHSettings) ShouldEnableWebSSH() bool {
	if s.WebSSHEnabled == nil {
		return true
	}
	return *s.WebSSHEnabled
}
