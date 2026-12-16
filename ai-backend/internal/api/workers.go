package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
	"github.com/qa-automation/ai-backend/internal/services/executor"
)

func canManageWorkers(req *http.Request) bool {
	u, ok := auth.GetUser(req.Context())
	if !ok {
		return true // auth disabled (dev/test)
	}
	return u.Role == "Admin" || u.Role == "DevOps"
}

func (r *Router) handleWorkers(w http.ResponseWriter, req *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(req.URL.Path, "/api/workers"), "/")

	if rest == "" {
		switch req.Method {
		case http.MethodGet:
			if r.workerPool == nil {
				writeJSON(w, http.StatusOK, map[string]any{"workers": []executor.WorkerStatus{}})
				return
			}
			statuses, err := r.workerPool.Statuses(req.Context())
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"workers": statuses})
			return
		case http.MethodPost:
			if !canManageWorkers(req) {
				writeJSONError(w, http.StatusForbidden, "Admin or DevOps role required")
				return
			}
			if r.workerPool == nil || r.workerPool.Store() == nil {
				writeJSONError(w, http.StatusServiceUnavailable, "worker store unavailable")
				return
			}
			var in executor.WorkerInput
			if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 32<<10)).Decode(&in); err != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
				return
			}
			if in.MaxConcurrency == 0 {
				in.MaxConcurrency = 1
			}
			if in.MaxQueue == 0 {
				in.MaxQueue = 10
			}
			wrk, err := r.workerPool.Store().Create(req.Context(), in)
			if err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, configstore.ErrNoKey) {
					status = http.StatusServiceUnavailable
				} else if strings.Contains(err.Error(), "Duplicate entry") {
					status = http.StatusConflict
				}
				writeJSONError(w, status, err.Error())
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"worker": wrk})
			return
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
	}

	parts := strings.Split(rest, "/")
	id := parts[0]
	if len(parts) == 2 && parts[1] == "test" && req.Method == http.MethodPost {
		if r.workerPool == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "worker pool unavailable")
			return
		}
		st, err := r.workerPool.TestWorker(req.Context(), id)
		if errors.Is(err, executor.ErrWorkerNotFound) {
			writeJSONError(w, http.StatusNotFound, "worker not found")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"worker": st})
		return
	}

	if len(parts) == 2 && parts[1] == "smoke-test" && req.Method == http.MethodPost {
		if !canManageWorkers(req) {
			writeJSONError(w, http.StatusForbidden, "Admin or DevOps role required")
			return
		}
		if r.workerPool == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "worker pool unavailable")
			return
		}
		name, res, err := r.workerPool.SmokeTestWorker(req.Context(), id)
		if errors.Is(err, executor.ErrWorkerNotFound) {
			writeJSONError(w, http.StatusNotFound, "worker not found")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"worker_id": id, "worker_name": name, "result": res})
		return
	}

	if len(parts) != 1 {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}

	if !canManageWorkers(req) {
		writeJSONError(w, http.StatusForbidden, "Admin or DevOps role required")
		return
	}
	if r.workerPool == nil || r.workerPool.Store() == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "worker store unavailable")
		return
	}
	if id == executor.EnvDefaultWorkerID {
		writeJSONError(w, http.StatusBadRequest, "the env-default worker is read-only; add a worker in Settings to override it")
		return
	}

	switch req.Method {
	case http.MethodPut:
		var in executor.WorkerInput
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 32<<10)).Decode(&in); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		wrk, err := r.workerPool.Store().Update(req.Context(), id, in)
		if errors.Is(err, executor.ErrWorkerNotFound) {
			writeJSONError(w, http.StatusNotFound, "worker not found")
			return
		}
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, configstore.ErrNoKey) {
				status = http.StatusServiceUnavailable
			} else if strings.Contains(err.Error(), "Duplicate entry") {
				status = http.StatusConflict
			}
			writeJSONError(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"worker": wrk})
	case http.MethodDelete:
		err := r.workerPool.Store().Delete(req.Context(), id)
		if errors.Is(err, executor.ErrWorkerNotFound) {
			writeJSONError(w, http.StatusNotFound, "worker not found")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
