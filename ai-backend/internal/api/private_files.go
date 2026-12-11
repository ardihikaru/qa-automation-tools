package api

// AUTOMATION_PRIVATE_FILES.md: the git-ignored files of the automation clone's test-data/private,
// listed, shown, written and deleted by a real Admin. File access lives in repopool
// (privatefiles_linux.go: fd-relative, O_NOFOLLOW, pool lock, fchown before rename).
//
//	GET    /api/products/{id}/private-files          list
//	GET    /api/products/{id}/private-files/{name}   content (audited as view)
//	PUT    /api/products/{id}/private-files/{name}   {content} create or replace (audited as set)
//	DELETE /api/products/{id}/private-files/{name}   (audited as clear)

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

const privateFilesTimeout = 20 * time.Second

type privateFileView struct {
	Name     string    `json:"name"`
	Content  string    `json:"content"`
	ReadOnly bool      `json:"read_only"`
	Modified time.Time `json:"modified_at"`
}

type privateFilesList struct {
	AutomationRepo automationRepoRef      `json:"automation_repo"`
	Dir            string                 `json:"dir"`
	Files          []repopool.PrivateFile `json:"files"`
}

type automationRepoRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func (r *Router) handlePrivateFiles(w http.ResponseWriter, req *http.Request, pid int, sub []string) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(req.Context(), privateFilesTimeout)
	defer cancel()
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can open the private files")
		return
	}
	if len(sub) > 1 {
		writeCodedError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	name := ""
	if len(sub) == 1 {
		name = sub[0]
		if repopool.CheckPrivateName(name) != nil {
			writeCodedError(w, http.StatusBadRequest, "invalid", "invalid file name")
			return
		}
	}
	var exists int
	if err := r.getDB().QueryRow(ctx, `SELECT COUNT(*) FROM products WHERE id = ?`, pid).Scan(&exists); err != nil || exists == 0 {
		writeCodedError(w, http.StatusNotFound, "not_found", "product not found")
		return
	}
	repo, err := loadAutomationRepo(ctx, r.getDB(), pid)
	if err != nil {
		log.Printf("private files: automation repo of product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	if repo == nil || r.repoPool == nil {
		writeCodedError(w, http.StatusConflict, "no_repo", "this product has no automation repo in the pool")
		return
	}
	abs, err := r.repoPool.ResolveDir(repo.ProjectDir())
	if err != nil {
		writeCodedError(w, http.StatusConflict, "no_repo", "the automation repo is not available in the pool")
		return
	}
	scope := "repo:" + strconv.Itoa(repo.ID)
	auditKey := "private_file:" + name

	switch {
	case req.Method == http.MethodGet && name == "":
		files, err := r.repoPool.ListPrivate(abs)
		if err != nil {
			r.privateFileError(w, pid, err)
			return
		}
		writeJSON(w, http.StatusOK, privateFilesList{AutomationRepo: automationRepoRef{ID: repo.ID, Name: repo.Name}, Dir: repopool.PrivateDir, Files: files})
	case req.Method == http.MethodGet:
		b, fi, err := r.repoPool.ReadPrivate(abs, name)
		if err != nil {
			r.privateFileError(w, pid, err)
			return
		}
		if !utf8.Valid(b) {
			writeCodedError(w, http.StatusConflict, "not_text", "the file is not UTF-8 text")
			return
		}
		if !r.auditPrivate(ctx, req, scope, auditKey, configstore.ActionView) {
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		writeJSON(w, http.StatusOK, privateFileView{Name: fi.Name, Content: string(b), ReadOnly: fi.ReadOnly, Modified: fi.Modified})
	case req.Method == http.MethodPut && name != "":
		var body struct {
			Content *string `json:"content"`
		}
		if !decodeStrictJSON(w, req, 300<<10, &body) {
			return
		}
		if body.Content == nil {
			writeCodedError(w, http.StatusBadRequest, "invalid", "content is required")
			return
		}
		content := *body.Content
		switch {
		case len(content) > repopool.MaxPrivateFileBytes:
			writeCodedError(w, http.StatusBadRequest, "invalid", "content is larger than 256 KiB")
			return
		case !utf8.ValidString(content):
			writeCodedError(w, http.StatusBadRequest, "invalid", "content is not UTF-8 text")
			return
		case hasSuffix(name, ".json") && !json.Valid([]byte(content)):
			writeCodedError(w, http.StatusBadRequest, "invalid", "content is not valid JSON")
			return
		}
		fi, err := r.repoPool.WritePrivate(ctx, abs, name, []byte(content))
		if err != nil {
			r.privateFileError(w, pid, err)
			return
		}
		r.auditPrivate(ctx, req, scope, auditKey, configstore.ActionSet)
		writeJSON(w, http.StatusOK, privateFileView{Name: fi.Name, Content: content, ReadOnly: fi.ReadOnly, Modified: fi.Modified})
	case req.Method == http.MethodDelete && name != "":
		if err := r.repoPool.DeletePrivate(ctx, abs, name); err != nil {
			r.privateFileError(w, pid, err)
			return
		}
		r.auditPrivate(ctx, req, scope, auditKey, configstore.ActionClear)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func hasSuffix(s, suf string) bool { return len(s) >= len(suf) && s[len(s)-len(suf):] == suf }

// auditPrivate writes the audit row (names only). A failed audit is logged; for a view it also
// withholds the content (returns false).
func (r *Router) auditPrivate(ctx context.Context, req *http.Request, scope, key, action string) bool {
	if err := r.config.store.RecordAudit(ctx, configActor(req), scope, key, action); err != nil {
		log.Printf("private files: audit %s %s: %v", scope, action, errSummary(err))
		return false
	}
	return true
}

// privateFileError maps repopool refusals to fixed messages; it never echoes content.
func (r *Router) privateFileError(w http.ResponseWriter, pid int, err error) {
	switch {
	case errors.Is(err, repopool.ErrPrivateName):
		writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, repopool.ErrPrivateTooLarge):
		writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
	case errors.Is(err, repopool.ErrPrivateNotFound):
		writeCodedError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, repopool.ErrPrivateReadOnly):
		writeCodedError(w, http.StatusConflict, "read_only", err.Error())
	case errors.Is(err, repopool.ErrPrivateNotIgnored):
		writeCodedError(w, http.StatusConflict, "not_ignored", err.Error())
	case errors.Is(err, repopool.ErrPrivateTooMany):
		writeCodedError(w, http.StatusConflict, "too_many", err.Error())
	case errors.Is(err, repopool.ErrPrivateNotRegular), errors.Is(err, repopool.ErrPrivateDir):
		writeCodedError(w, http.StatusConflict, "not_regular", err.Error())
	case errors.Is(err, repopool.ErrBusy), errors.Is(err, context.DeadlineExceeded):
		writeCodedError(w, http.StatusConflict, "busy", "the automation repo is busy (sync or checkout running): retry in a moment")
	default:
		log.Printf("private files: product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}
