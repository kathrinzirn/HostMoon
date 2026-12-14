package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidID 表示标识符为空、包含非法字符或疑似路径穿越。
var ErrInvalidID = errors.New("invalid identifier")

// validIDPattern 允许小写字母开头、总长 2..64 且仅含 [a-z0-9_-] 的安全标识符，
// 覆盖 host_<hex>、legacy_<id>、svc_<hex>、chk-* 等全部业务 ID，天然拒绝 / \ .. 与空白字符。
var validIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,63}$`)

// ValidID 严格校验业务实体 ID，防止空串与路径穿越。
func ValidID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	if strings.ContainsAny(id, `/\.`) || strings.Contains(id, "..") {
		return false
	}
	return validIDPattern.MatchString(id)
}

// SafeHostID 校验 hostID 是否为可安全用于路径拼接与存储查询的合法标识符。
func SafeHostID(id string) error {
	if !ValidID(id) {
		return fmt.Errorf("%w: host_id %q", ErrInvalidID, id)
	}
	return nil
}
