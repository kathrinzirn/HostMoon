package directssh

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"hostmoon/pkg/model"
	"hostmoon/pkg/protocol"
)

const (
	maxPreparedSlots = 32
	sha256HexLen     = 64
)

type slotState uint8

const (
	slotEmpty slotState = iota
	slotPrepared
	slotConsuming
)

type preparedSlot struct {
	state         slotState
	grantID       string
	digestBytes   [sha256HexLen]byte
	sessionRef    string
	targetUser    string
	hostID        string
	instID        string
	displayName   string
	maxLeaseSec   int
	createdAtUnix int64
	expiresAtUnix int64
	expiresMono   time.Time
	ctrlGen       uint64
}

var dummyDigest [sha256HexLen]byte

// grantStore 固定容量 Prepared 槽表：全槽常量时间摘要比对，原子 Prepared -> Consuming -> 烧毁，
// 确保非法/过期/重放令牌在本地直接拒绝，对控制面产生 0 次核销 RPC。
type grantStore struct {
	mu    sync.Mutex
	slots [maxPreparedSlots]preparedSlot
	nowFn func() time.Time
}

func newGrantStore(nowFn func() time.Time) *grantStore {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &grantStore{nowFn: nowFn}
}

func (g *grantStore) now() time.Time {
	return g.nowFn()
}

// Prepare 登记一条控制面预下发的 Grant 摘要。
func (g *grantStore) Prepare(req protocol.SSHPrepareGrantMsg, ctrlGen uint64) error {
	digest := strings.ToLower(strings.TrimSpace(req.TokenSHA256))
	if len(digest) != sha256HexLen {
		return errors.New("invalid token_sha256 length")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return errors.New("invalid token_sha256 hex")
	}
	if strings.TrimSpace(req.GrantID) == "" || strings.TrimSpace(req.SessionRef) == "" {
		return errors.New("missing grant_id or session_ref")
	}
	if !model.ValidSSHUsername(req.TargetUser) {
		return errors.New("invalid target_user")
	}

	now := g.now()
	ttl := time.Unix(req.ExpiresAt, 0).Sub(now)
	if ttl <= 0 {
		return errors.New("grant already expired")
	}
	if maxTTL := time.Duration(model.MaxSSHGrantTTLSec+15) * time.Second; ttl > maxTTL {
		ttl = maxTTL
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	g.gcLocked(now)

	// 幂等防重复 GrantID 或寻找空槽
	freeIdx := -1
	for i := range g.slots {
		if g.slots[i].state != slotEmpty && g.slots[i].grantID == req.GrantID {
			return errors.New("duplicate grant_id")
		}
		if g.slots[i].state == slotEmpty && freeIdx < 0 {
			freeIdx = i
		}
	}
	if freeIdx < 0 {
		return errors.New("prepared grant table full")
	}

	var slot preparedSlot
	slot.state = slotPrepared
	slot.grantID = req.GrantID
	copy(slot.digestBytes[:], digest)
	slot.sessionRef = req.SessionRef
	slot.targetUser = req.TargetUser
	slot.hostID = req.HostID
	slot.instID = req.InstID
	slot.displayName = sanitizeDisplayName(req.DisplayName)
	slot.maxLeaseSec = model.ClampSSHLeaseSec(req.MaxLeaseSec)
	slot.createdAtUnix = now.UTC().Unix()
	slot.expiresAtUnix = req.ExpiresAt
	slot.expiresMono = now.Add(ttl)
	slot.ctrlGen = ctrlGen
	g.slots[freeIdx] = slot
	return nil
}

// HasValidPrepared 返回当前是否存在至少一个未过期且仍处于 Prepared 状态的槽位。
func (g *grantStore) HasValidPrepared() bool {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gcLocked(now)
	for i := range g.slots {
		if g.slots[i].state == slotPrepared {
			return true
		}
	}
	return false
}

// PendingCount 返回 Prepared + Consuming 槽总数（供按需监听空闲判断使用）。
func (g *grantStore) PendingCount() int {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gcLocked(now)
	n := 0
	for i := range g.slots {
		if g.slots[i].state != slotEmpty {
			n++
		}
	}
	return n
}

// Claim 恒时扫描全部 32 槽比对 digestHex，不在首个匹配处提前退出；
// 命中有效 Prepared 槽时原子切为 Consuming 并返回槽副本与下标。
func (g *grantStore) Claim(digestHex, hostID, instID string, ctrlGen uint64) (preparedSlot, int, bool) {
	if len(digestHex) != sha256HexLen {
		return preparedSlot{}, -1, false
	}
	var target [sha256HexLen]byte
	copy(target[:], digestHex)

	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()

	g.gcLocked(now)

	matchedIdx := -1
	matched := 0
	for i := range g.slots {
		cmpSlice := dummyDigest[:]
		if g.slots[i].state != slotEmpty {
			cmpSlice = g.slots[i].digestBytes[:]
		}
		eq := subtle.ConstantTimeCompare(target[:], cmpSlice)
		isPrep := 0
		if g.slots[i].state == slotPrepared {
			isPrep = 1
		}
		hit := eq & isPrep
		matchedIdx = subtle.ConstantTimeSelect(hit, i, matchedIdx)
		matched |= hit
	}

	if matched != 1 || matchedIdx < 0 {
		return preparedSlot{}, -1, false
	}
	slot := &g.slots[matchedIdx]
	if slot.state != slotPrepared || now.After(slot.expiresMono) || now.UTC().Unix() > slot.expiresAtUnix {
		return preparedSlot{}, -1, false
	}
	if (hostID != "" && slot.hostID != hostID) || (instID != "" && slot.instID != instID) {
		return preparedSlot{}, -1, false
	}
	if ctrlGen != 0 && slot.ctrlGen != ctrlGen {
		return preparedSlot{}, -1, false
	}

	slot.state = slotConsuming
	return *slot, matchedIdx, true
}

// Burn 无论核销成功还是失败，立即烧毁对应槽位并清零摘要内存。
func (g *grantStore) Burn(idx int, grantID string) {
	if idx < 0 || idx >= maxPreparedSlots {
		return
	}
	g.mu.Lock()
	if g.slots[idx].grantID == grantID {
		g.slots[idx] = preparedSlot{}
	}
	g.mu.Unlock()
}

// RevokeBySession 清空指定 sessionRef 的全部未消费 Prepared 槽。
func (g *grantStore) RevokeBySession(sessionRef string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	removed := 0
	for i := range g.slots {
		if g.slots[i].state == slotPrepared && g.slots[i].sessionRef == sessionRef {
			g.slots[i] = preparedSlot{}
			removed++
		}
	}
	return removed
}

// ClearPrepared 清空全部未消费的 Prepared 槽（Drain / 控制面断连 / scope=all 撤销时调用）。
func (g *grantStore) ClearPrepared() int {
	return g.ClearPreparedBefore(0)
}

// ClearPreparedBefore 清空早于等于 issuedBeforeUnix 创建的 Prepared 槽（<=0 时清空全部）。
func (g *grantStore) ClearPreparedBefore(issuedBeforeUnix int64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	removed := 0
	for i := range g.slots {
		if g.slots[i].state == slotPrepared {
			if issuedBeforeUnix <= 0 || g.slots[i].createdAtUnix <= issuedBeforeUnix {
				g.slots[i] = preparedSlot{}
				removed++
			}
		}
	}
	return removed
}

// ClearDisallowed 在本机策略或白名单收紧时，立即清空目标账户不再被允许的 Prepared 槽（P0-2）。
func (g *grantStore) ClearDisallowed(allowedUsers []string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	removed := 0
	for i := range g.slots {
		if g.slots[i].state == slotPrepared && !slices.Contains(allowedUsers, g.slots[i].targetUser) {
			g.slots[i] = preparedSlot{}
			removed++
		}
	}
	return removed
}

func (g *grantStore) gcLocked(now time.Time) {
	nowUnix := now.UTC().Unix()
	for i := range g.slots {
		if g.slots[i].state == slotPrepared {
			if now.After(g.slots[i].expiresMono) || nowUnix > g.slots[i].expiresAtUnix {
				g.slots[i] = preparedSlot{}
			}
		}
	}
}
