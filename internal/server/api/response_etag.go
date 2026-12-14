package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// writeJSONWithWeakETag 输出带轻量弱 ETag（W/"<sha256-24hex>"）与 private, no-cache 的 JSON 响应。
// 复用 RFC 9110 §13.1.2 etagMatches；弱 ETag 不被 gzipResponseWriter 追加 -gz 后缀，gzip 与 identity 表示均可精准命中 304。
func writeJSONWithWeakETag(w http.ResponseWriter, r *http.Request, v any) {
	writeJSONWithWeakETagCache(w, r, v, "private, no-cache")
}

func writeJSONWithWeakETagCache(w http.ResponseWriter, r *http.Request, v any, cacheControl string) {
	raw, err := json.Marshal(v)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sum := sha256.Sum256(raw)
	etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}
	h.Set("ETag", etag)
	appendVaryHeader(h, "Accept-Encoding")
	if etagMatches(strings.Join(r.Header.Values("If-None-Match"), ","), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		h.Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func writeResultWithWeakETag(w http.ResponseWriter, r *http.Request, v any, err error) {
	if err != nil {
		writeResult(w, nil, err)
		return
	}
	writeJSONWithWeakETag(w, r, v)
}
