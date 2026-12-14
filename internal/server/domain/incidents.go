package domain

import (
	"errors"

	"hostmoon/internal/server/storage"
	"hostmoon/pkg/model"
)

// ListIncidents 将调用方范围放在计数与分页之前，旧调用仍返回数组。
func (s *Service) ListIncidents(caller Caller, q storage.IncidentQuery) (any, error) {
	if err := s.Authorize(caller, model.ScopeReadOnly, q.HostID); err != nil {
		return nil, err
	}
	if q.Limit < 0 || q.Limit > 200 {
		return nil, errors.New("limit 必须为 1 到 200")
	}
	var ids []string
	if q.HostID != "" {
		ids = []string{q.HostID}
	} else {
		var err error
		ids, err = s.scopedHostIDs(caller)
		if err != nil {
			return nil, err
		}
	}
	q.Paged = q.Paged || q.Cursor != ""
	page, err := s.Meta.IncidentPage(q, ids)
	if err != nil {
		return nil, err
	}
	if q.Paged {
		return page, nil
	}
	return page.Items, nil
}

// nil 允许全局查询，受限调用方即使没有匹配主机也始终返回非 nil 切片。
func (s *Service) scopedHostIDs(c Caller) ([]string, error) {
	if !c.IsHostScoped() {
		return nil, nil
	}
	hosts, err := s.Meta.ListHosts()
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if c.CanAccessHost(h) {
			ids = append(ids, h.ID)
		}
	}
	return ids, nil
}
