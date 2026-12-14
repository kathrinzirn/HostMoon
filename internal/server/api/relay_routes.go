package api

import (
	"net/http"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/model"
)

// handleRelayRoutes 管理全局路径中继设置。
// GET    /api/v1/network/relay-routes
// PUT    /api/v1/network/relay-routes  {"host_a_id":"...","host_b_id":"...","relay_host_id":"...","segment_a_family":"auto|ipv4|ipv6","segment_b_family":"auto|ipv4|ipv6"}
// DELETE /api/v1/network/relay-routes?id=... 或 ?host_a_id=...&host_b_id=...
func (s *Servers) handleRelayRoutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	switch r.Method {
	case http.MethodGet:
		items, err := s.svc.ListRelayRouteRules(caller)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})

	case http.MethodPut, http.MethodPost:
		var req struct {
			HostAID        string                  `json:"host_a_id"`
			HostBID        string                  `json:"host_b_id"`
			RelayHostID    string                  `json:"relay_host_id"`
			SegmentAFamily *model.TransferIPFamily `json:"segment_a_family"`
			SegmentBFamily *model.TransferIPFamily `json:"segment_b_family"`
		}
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
			return
		}
		rule, err := s.svc.SetRelayRouteRuleWithOptions(caller, req.HostAID, req.HostBID, req.RelayHostID, req.SegmentAFamily, req.SegmentBFamily)
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rule": rule})

	case http.MethodDelete:
		q := r.URL.Query()
		id := strings.TrimSpace(q.Get("id"))
		hostA := strings.TrimSpace(q.Get("host_a_id"))
		hostB := strings.TrimSpace(q.Get("host_b_id"))
		if id == "" && (hostA == "" || hostB == "") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请提供 id 或 host_a_id + host_b_id"})
			return
		}
		if err := s.svc.DeleteRelayRouteRule(caller, id, hostA, hostB); err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleEvaluateRelayRoute 实时评估两段链路在 Auto 下的实际 IPv4/IPv6 选择与直连/中继参考延迟。
// GET /api/v1/network/relay-routes/evaluate?host_a_id=...&host_b_id=...&relay_host_id=...&segment_a_family=auto&segment_b_family=auto
func (s *Servers) handleEvaluateRelayRoute(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	ev, err := s.svc.EvaluateRelayRoute(
		r.Context(),
		caller,
		q.Get("host_a_id"),
		q.Get("host_b_id"),
		q.Get("relay_host_id"),
		model.TransferIPFamily(q.Get("segment_a_family")),
		model.TransferIPFamily(q.Get("segment_b_family")),
	)
	writeResult(w, ev, err)
}
