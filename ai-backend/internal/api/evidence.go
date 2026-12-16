package api

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/evidence"
)

var evidenceIDRe = regexp.MustCompile(`^ev-[a-f0-9]{16,32}$`)

// handleCaseEvidences serves GET /api/products/{id}/knowledge/test-cases/{code}/evidences.
func (r *Router) handleCaseEvidences(w http.ResponseWriter, req *http.Request, pid int, code string) {
	if req.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.evidenceStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"evidences": []evidence.Record{}, "enabled": false})
		return
	}
	list, err := r.evidenceStore.ListByCase(req.Context(), pid, code)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list video evidences")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"evidences": list, "enabled": true})
}

// handleEvidenceVideo serves GET|HEAD /api/evidence/videos/{id}?token=<hmac>[&download=1].
// Uses a signed HMAC-SHA256 URL token instead of session cookies so <video> tags and downloads
// cannot be opened publicly without a valid unexpired token.
func (r *Router) handleEvidenceVideo(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.evidenceStore == nil {
		writeJSONError(w, http.StatusNotFound, "video evidence not available")
		return
	}
	id := strings.TrimPrefix(req.URL.Path, "/api/evidence/videos/")
	if !evidenceIDRe.MatchString(id) {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	tok := req.URL.Query().Get("token")
	if !r.evidenceStore.VerifyToken(id, tok, time.Now()) {
		writeJSONError(w, http.StatusUnauthorized, "invalid or expired video token")
		return
	}
	rec, fullPath, err := r.evidenceStore.Get(req.Context(), id)
	if errors.Is(err, evidence.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "video not found or expired")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not read video")
		return
	}
	f, err := os.Open(fullPath)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "video file missing")
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", rec.ContentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	if req.URL.Query().Get("download") == "1" {
		fname := fmt.Sprintf("%s-%s.webm", rec.CaseCode, rec.CreatedAt.UTC().Format("20060102-150405"))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
	}
	http.ServeContent(w, req, rec.ID+".webm", rec.CreatedAt, f)
}
