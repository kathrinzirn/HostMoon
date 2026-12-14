package api

import (
	"net/http"
	"strings"

	"hostmoon/internal/server/domain"
)

// handleBandwidthStart 启动一次异步双向单线程 Agent TLS 带宽测量（返回 202 Accepted）。
// POST /api/v1/network/bandwidth/start
func (s *Servers) handleBandwidthStart(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req domain.StartBandwidthTestReq
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json: " + err.Error()})
		return
	}
	res, err := s.svc.StartBandwidthTest(r.Context(), caller, req)
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

// handleBandwidthSubroutes 处理带宽测速任务查询与取消。
// GET  /api/v1/network/bandwidth/{test_id}
// POST /api/v1/network/bandwidth/{test_id}/cancel
func (s *Servers) handleBandwidthSubroutes(w http.ResponseWriter, r *http.Request, caller domain.Caller) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/network/bandwidth/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	testID := strings.TrimSpace(parts[0])
	if testID == "" {
		http.NotFound(w, r)
		return
	}

	if len(parts) == 1 && r.Method == http.MethodGet {
		res, err := s.svc.GetBandwidthTest(caller, testID)
		writeResult(w, res, err)
		return
	}
	if len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost {
		res, err := s.svc.CancelBandwidthTest(caller, testID)
		writeResult(w, res, err)
		return
	}
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}
