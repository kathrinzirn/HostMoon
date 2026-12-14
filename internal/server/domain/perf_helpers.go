package domain

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hostmoon/pkg/model"
)

// runBounded 使用至多 limit 个 worker 并发执行 [0, n) 下标任务；n<=1 或 limit<=1 时原地串行执行。
func runBounded(n, limit int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if n == 1 || limit <= 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	workers := limit
	if n < workers {
		workers = n
	}
	var cursor atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(cursor.Add(1) - 1)
				if idx >= n {
					return
				}
				fn(idx)
			}
		}()
	}
	wg.Wait()
}

const (
	fleetOverviewCacheTTL   = 2 * time.Second
	maxAgentBinCacheEntries = 32
	maxGeoEnrichFailSize    = 4096
)

type cachedFleetOverview struct {
	data    *FleetOverview
	builtAt time.Time
	gen     uint64
}

func cloneFleetOverview(src *FleetOverview) *FleetOverview {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Hosts != nil {
		cp.Hosts = make([]HostOverviewItem, len(src.Hosts))
		copy(cp.Hosts, src.Hosts)
	}
	return &cp
}

type agentBinCacheKey struct {
	goos        string
	goarch      string
	absPath     string
	size        int64
	modTimeNano int64
	edPub       string
	pqPub       string
}

type agentBinCacheEntry struct {
	sha256Hex string
	sigB64    string
	pqSigB64  string
	hasPQ     bool
}

func (s *Service) computeBillingSummarySingleflight(h model.Host, now time.Time) model.BillingSummary {
	if s == nil || s.Metrics == nil {
		return model.BillingSummary{}
	}
	b := h.Billing
	key := fmt.Sprintf("%s|%d|%s|%s|%.6f|%s|%s|%v|%s",
		h.ID,
		now.Unix()/300,
		b.Cycle,
		b.ResetScheduleUTC,
		b.QuotaGB,
		b.BillingMode,
		b.P95Mode,
		b.UseBinaryUnit,
		strings.Join(b.IncludeNICs, ","),
	)
	res, _ := s.billingFlight.Do(key, func() (model.BillingSummary, error) {
		return s.Metrics.ComputeBillingSummary(h, now), nil
	})
	return res
}
