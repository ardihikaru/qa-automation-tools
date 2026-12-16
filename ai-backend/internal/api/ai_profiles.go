package api

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

// SetProfileStore attaches the AI profile store to the router.
func (r *Router) SetProfileStore(ps *ai.ProfileStore) { r.aiProfiles = ps }

// handleAIProfiles serves:
//   GET  /api/settings/ai-profiles            (Admin, DevOps) — list profiles (never secrets)
//   POST /api/settings/ai-profiles            (real Admin)    — create profile
func (r *Router) handleAIProfiles(w http.ResponseWriter, req *http.Request) {
	if r.aiProfiles == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "AI profiles are not configured")
		return
	}
	switch req.Method {
	case http.MethodGet:
		if !canReadConfig(req) {
			writeJSONError(w, http.StatusForbidden, "only Admin or DevOps can view AI profiles")
			return
		}
		list, err := r.aiProfiles.List(req.Context())
		if err != nil {
			log.Printf("ai-profiles list: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "could not load AI profiles")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"storage_enabled": r.aiProfiles.StorageEnabled(),
			"can_edit":        realAdmin(req) && r.aiProfiles.StorageEnabled(),
			"profiles":        list,
		})
	case http.MethodPost:
		if !realAdmin(req) {
			writeJSONError(w, http.StatusForbidden, "only a real Admin can add an AI profile")
			return
		}
		var in ai.ProfileInput
		if !decodeStrictJSON(w, req, 32<<10, &in) {
			return
		}
		actor := configActor(req)
		p, err := r.aiProfiles.Save(req.Context(), in, actor.ID, actor.Name)
		if err != nil {
			writeProfileError(w, err)
			return
		}
		log.Printf("ai-profiles: saved %q (default=%v) by %s", p.ID, p.IsDefault, actor.Name)
		writeJSON(w, http.StatusCreated, p)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// handleAIProfileItem serves:
//   PUT    /api/settings/ai-profiles/{id}          (real Admin) — update profile
//   DELETE /api/settings/ai-profiles/{id}          (real Admin) — delete non-default profile
//   POST   /api/settings/ai-profiles/{id}/default  (real Admin) — set as active default
//   POST   /api/settings/ai-profiles/{id}/test     (real Admin) — live connectivity probe
func (r *Router) handleAIProfileItem(w http.ResponseWriter, req *http.Request) {
	if r.aiProfiles == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "AI profiles are not configured")
		return
	}
	if !realAdmin(req) {
		writeJSONError(w, http.StatusForbidden, "only a real Admin can manage AI profiles")
		return
	}
	rest := strings.TrimPrefix(req.URL.Path, "/api/settings/ai-profiles/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		writeJSONError(w, http.StatusNotFound, "profile id required")
		return
	}
	parts := strings.Split(rest, "/")
	id := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	} else if len(parts) > 2 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}

	actor := configActor(req)
	switch action {
	case "":
		switch req.Method {
		case http.MethodPut:
			var in ai.ProfileInput
			if !decodeStrictJSON(w, req, 32<<10, &in) {
				return
			}
			in.ID = id
			p, err := r.aiProfiles.Save(req.Context(), in, actor.ID, actor.Name)
			if err != nil {
				writeProfileError(w, err)
				return
			}
			log.Printf("ai-profiles: updated %q by %s", p.ID, actor.Name)
			writeJSON(w, http.StatusOK, p)
		case http.MethodDelete:
			if err := r.aiProfiles.Delete(req.Context(), id); err != nil {
				writeProfileError(w, err)
				return
			}
			log.Printf("ai-profiles: deleted %q by %s", id, actor.Name)
			writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "default":
		if req.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if err := r.aiProfiles.SetDefault(req.Context(), id, actor.ID, actor.Name); err != nil {
			writeProfileError(w, err)
			return
		}
		log.Printf("ai-profiles: default set to %q by %s", id, actor.Name)
		list, _ := r.aiProfiles.List(req.Context())
		writeJSON(w, http.StatusOK, map[string]any{"default_id": id, "profiles": list})
	case "test":
		if req.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		p, creds, err := r.aiProfiles.GetWithCredentials(req.Context(), id)
		if err != nil {
			writeProfileError(w, err)
			return
		}
		res := ai.ProbeProfile(req.Context(), p, creds, r.aiProfiles.AllowPrivateURLs())
		writeJSON(w, http.StatusOK, res)
	default:
		writeJSONError(w, http.StatusNotFound, "unknown profile action")
	}
}

func writeProfileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ai.ErrProfileNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, ai.ErrCannotDeleteDefault):
		writeJSONError(w, http.StatusConflict, err.Error())
	case errors.Is(err, configstore.ErrNoKey):
		writeJSONError(w, http.StatusServiceUnavailable, "QATOOL_CONFIG_KEY is not set; encrypted profile storage is disabled")
	default:
		writeJSONError(w, http.StatusBadRequest, err.Error())
	}
}
