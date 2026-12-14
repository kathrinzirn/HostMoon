package alerting

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"hostmoon/pkg/model"
)

const recentSampleKeepSpan = 15 * time.Minute

// isRuleInQuietHours 判断当前时刻是否落入规则配置的每日免打扰静默时段（支持跨午夜，如 23:00-07:00）。
func isRuleInQuietHours(r model.AlertRule, now time.Time) bool {
	if r.QuietHours == nil || !r.QuietHours.Enabled {
		return false
	}
	startMin, ok1 := parseHHMM(r.QuietHours.Start)
	endMin, ok2 := parseHHMM(r.QuietHours.End)
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	tzName := strings.TrimSpace(r.QuietHours.Timezone)
	if tzName == "" {
		tzName = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	local := now.In(loc)
	curMin := local.Hour()*60 + local.Minute()
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	// 跨午夜时段：如 23:00 -> 07:00
	return curMin >= startMin || curMin < endMin
}

func parseHHMM(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

func shouldNotifyRecovery(r model.AlertRule) bool {
	if r.NotifyRecovery == nil {
		return true
	}
	return *r.NotifyRecovery
}

func formatShortWindow(sec int) string {
	if sec%3600 == 0 && sec >= 3600 {
		return fmt.Sprintf("%dh", sec/3600)
	}
	if sec%60 == 0 && sec >= 60 {
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%ds", sec)
}
