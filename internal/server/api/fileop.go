package api

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"hostmoon/internal/server/domain"
	"hostmoon/pkg/protocol"
)

func parseOctalMode(raw string) uint32 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0o644
	}
	v, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || v == 0 || v > 0o777 {
		return 0o644
	}
	return uint32(v)
}

func (s *Servers) handleHostFilesSubroute(w http.ResponseWriter, r *http.Request, caller domain.Caller, hostID string, subParts []string) {
	if len(subParts) == 0 {
		http.NotFound(w, r)
		return
	}
	switch subParts[0] {
	case "upload":
		if r.Method != http.MethodPost && r.Method != http.MethodPut {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		dstPath := strings.TrimSpace(q.Get("path"))
		mode := parseOctalMode(q.Get("mode"))
		expectedSHA := strings.TrimSpace(q.Get("sha256"))
		createParents := q.Get("mkdir") == "1" || q.Get("mkdir") == "true"

		var reader io.Reader = r.Body
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "multipart/form-data") {
			mr, err := r.MultipartReader()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid multipart body"})
				return
			}
			var filePart io.Reader
			for {
				part, perr := mr.NextPart()
				if perr == io.EOF {
					break
				}
				if perr != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": perr.Error()})
					return
				}
				if part.FormName() == "file" {
					filePart = part
					break
				}
				_ = part.Close()
			}
			if filePart == nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing multipart file field"})
				return
			}
			reader = filePart
		}

		resp, err := s.svc.StreamUploadHostFile(r.Context(), caller, hostID, dstPath, mode, expectedSHA, createParents, reader)
		writeResult(w, resp, err)

	case "download":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		srcPath := strings.TrimSpace(r.URL.Query().Get("path"))
		headersSent := false
		err := s.svc.StreamDownloadHostFile(r.Context(), caller, hostID, srcPath, func(meta protocol.FileOpResponse) {
			headersSent = true
			name := filepath.Base(meta.Path)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
			w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
			if meta.SHA256 != "" {
				w.Header().Set("X-HostMoon-SHA256", meta.SHA256)
			}
			w.WriteHeader(http.StatusOK)
		}, w)
		if err != nil && !headersSent {
			writeResult(w, nil, err)
		}

	case "list":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resp, err := s.svc.HostFileOp(r.Context(), caller, hostID, protocol.FileOpRequest{
			Action: "list",
			Path:   r.URL.Query().Get("path"),
		})
		writeResult(w, resp, err)

	case "stat":
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resp, err := s.svc.HostFileOp(r.Context(), caller, hostID, protocol.FileOpRequest{
			Action:   "stat",
			Path:     r.URL.Query().Get("path"),
			WithHash: r.URL.Query().Get("hash") == "1" || r.URL.Query().Get("hash") == "true",
		})
		writeResult(w, resp, err)

	case "op":
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req protocol.FileOpRequest
		if err := decodeJSONWithLimit(w, r, 4*1024*1024, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
			return
		}
		resp, err := s.svc.HostFileOp(r.Context(), caller, hostID, req)
		writeResult(w, resp, err)

	default:
		http.NotFound(w, r)
	}
}
