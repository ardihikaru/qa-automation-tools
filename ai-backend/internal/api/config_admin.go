package api

// CONFIGURATION_AND_SECRETS.md section 6: editable server settings, sealed in config_values.
//
//	GET    /api/config                      Admin, DevOps: registry with sources (never a secret value)
//	PUT    /api/config/{key} {value}        real Admin: validate, seal, audit
//	DELETE /api/config/{key}                real Admin: back to the deploy env value
//	POST   /api/config/test/{group}         real Admin: check a candidate, nothing stored or logged
//	GET    /api/config/audit?scope=&limit=  Admin, DevOps
//	GET    /api/admin/restart/preview       real Admin
//	POST   /api/admin/restart               real Admin {confirm:"restart", force?}: drain, then exit 0

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/configstore"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// configTestTimeout bounds one POST /api/config/test call.
const configTestTimeout = 10 * time.Second

// restartDelay lets the 202 reach the browser before the drain starts.
const restartDelay = 200 * time.Millisecond

// configState is the router's view of configuration storage.
type configState struct {
	store      *configstore.Store
	boot       *configstore.BootState
	restart    func()
	restarting atomic.Bool
	// probe hooks (tests replace them); nil = the real probes.
	probeGit  func(ctx context.Context, host, token, repoURL string) error
	probeHTTP func(ctx context.Context, rawURL, bearer string) (int, error)
	probeGAOS func(ctx context.Context, apiURL, token string) (bool, string)
}

// SetConfigStore wires the store and the boot state (CONFIGURATION_AND_SECRETS.md 4.5).
func (r *Router) SetConfigStore(st *configstore.Store, boot *configstore.BootState) {
	r.config.store, r.config.boot = st, boot
}

// SetRestartHook sets what POST /api/admin/restart calls after answering (main: drain, exit 0).
func (r *Router) SetRestartHook(fn func()) { r.config.restart = fn }

// canReadConfig: Admin or DevOps (an impersonated session reads with the target's role).
func canReadConfig(req *http.Request) bool { return canToggleWork(req) }

// configActor is the real user acting (realAdmin guarantees there is no impersonator).
func configActor(req *http.Request) configstore.Actor {
	u, _ := auth.GetUser(req.Context())
	if u == nil {
		return configstore.Actor{IP: clientIP(req)}
	}
	return configstore.Actor{ID: u.ID, Name: u.Username, IP: clientIP(req)}
}

func (r *Router) configEnabled() bool { return r.config.store.Enabled() }

func (r *Router) baseEnv(key string) string {
	if b := r.config.boot; b != nil {
		if v, ok := b.BaseEnv[key]; ok {
			return v
		}
	}
	return ""
}

// configuredValue is the value a key will have after the next restart: the stored one, else the
// deploy env one. ok is false when a stored row exists but cannot be opened.
func (r *Router) configuredValue(ctx context.Context, key string) (string, bool) {
	if st := r.config.store; st != nil && st.DB != nil {
		v, err := st.Get(ctx, configstore.ScopeServer, key)
		switch {
		case err == nil:
			return v, true
		case errors.Is(err, configstore.ErrNotFound):
		default:
			return r.baseEnv(key), false
		}
	}
	return r.baseEnv(key), true
}

func lengthClass(n int) string {
	switch {
	case n < 16:
		return "short"
	case n < 40:
		return "medium"
	default:
		return "long"
	}
}

type configKeyView struct {
	Key         string     `json:"key"`
	Label       string     `json:"label"`
	Help        string     `json:"help"`
	Placeholder string     `json:"placeholder"`
	Secret      bool       `json:"secret"`
	AllowEmpty  bool       `json:"allow_empty"`
	Host        string     `json:"host,omitempty"`
	Orphan      bool       `json:"orphan,omitempty"`
	Source      string     `json:"source"` // app | env | unset
	Set         bool       `json:"set"`
	LengthClass string     `json:"length_class,omitempty"`
	Value       *string    `json:"value"` // non-secret keys only
	UpdatedBy   string     `json:"updated_by,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
	Pending     bool       `json:"pending"`
	Error       string     `json:"error,omitempty"`
}

type configGroupView struct {
	ID     string          `json:"id"`
	Label  string          `json:"label"`
	Status string          `json:"status"`
	Keys   []configKeyView `json:"keys"`
}

type configPendingKey struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type configResponse struct {
	StorageEnabled bool               `json:"storage_enabled"`
	StorageReason  string             `json:"storage_reason"`
	KeyID          string             `json:"key_id"`
	BootID         string             `json:"boot_id"`
	BootedAt       *time.Time         `json:"booted_at,omitempty"`
	PendingRestart int                `json:"pending_restart"`
	Pending        []configPendingKey `json:"pending"`
	CanEdit        bool               `json:"can_edit"`
	CanRestart     bool               `json:"can_restart"`
	ReadOnlyReason string             `json:"read_only_reason"`
	Groups         []configGroupView  `json:"groups"`
}

// readOnlyReason says why the caller cannot edit ("" = can edit).
func (r *Router) readOnlyReason(req *http.Request) string {
	u, ok := auth.GetUser(req.Context())
	switch {
	case !ok:
		return "role"
	case u.Impersonator != nil:
		return "impersonating"
	case u.Role != "Admin":
		return "role"
	case !r.configEnabled():
		return "storage_disabled"
	}
	return ""
}

func (r *Router) groupStatus(ctx context.Context, id string) string {
	switch id {
	case "gaos":
		if r.gaos.Configured() {
			return "configured"
		}
		return "not_configured"
	case "git":
		n := len(repopool.GitHosts())
		tok := "no GitHub token"
		if os.Getenv("GH_TOKEN") != "" {
			tok = "GitHub token set"
		}
		return fmt.Sprintf("%s, %d other host%s", tok, n, map[bool]string{true: "", false: "s"}[n == 1])
	case "ai":
		if r.aiService == nil {
			return "not_configured"
		}
		return r.aiService.Health(ctx)
	case "executor":
		if r.executor == nil {
			return "not_configured"
		}
		return r.executor.Health(ctx)
	case "objectstore":
		if r.exports != nil {
			return "configured"
		}
		return "not_configured"
	}
	return ""
}

// buildConfig assembles GET /api/config. Secret values are opened only to measure their length.
func (r *Router) buildConfig(ctx context.Context, req *http.Request) (configResponse, error) {
	out := configResponse{Pending: []configPendingKey{}, Groups: []configGroupView{}}
	st, boot := r.config.store, r.config.boot
	if boot != nil {
		out.BootID = boot.BootID
		t := boot.BootedAt
		out.BootedAt = &t
		out.StorageReason = boot.Reason
		out.KeyID = boot.KeyID
	} else {
		out.StorageReason = "not wired"
	}
	out.StorageEnabled = r.configEnabled()
	out.ReadOnlyReason = r.readOnlyReason(req)
	out.CanEdit = out.ReadOnlyReason == ""
	out.CanRestart = realAdmin(req) && r.config.restart != nil

	metas := map[string]configstore.Meta{}
	var metaList []configstore.Meta
	if st != nil && st.DB != nil {
		list, err := st.List(ctx, configstore.ScopeServer)
		if err != nil {
			return out, err
		}
		metaList = list
		for _, m := range list {
			metas[m.Key] = m
		}
	}
	pending := map[string]bool{}
	for _, k := range boot.Pending(metaList) {
		pending[k] = true
	}
	hostsValue, _ := r.configuredValue(ctx, "QA_GIT_HOSTS")
	entries := configstore.Entries(hostsValue)
	listed := map[string]bool{}
	labels := map[string]string{}
	byGroup := map[string][]configKeyView{}
	view := func(e configstore.Entry) configKeyView {
		v := configKeyView{Key: e.Key, Label: e.Label, Help: e.Help, Placeholder: e.Placeholder, Secret: e.Secret, AllowEmpty: e.AllowEmpty, Host: e.HostToken, Pending: pending[e.Key]}
		if boot != nil {
			if why, ok := boot.Failed[e.Key]; ok && !v.Pending {
				v.Error = "stored value not applied at the last start: " + why
			}
		}
		if m, ok := metas[e.Key]; ok {
			v.Source = "app"
			v.Set = true
			v.UpdatedBy = m.UpdatedBy
			t := m.UpdatedAt
			v.UpdatedAt = &t
			val, err := st.Get(ctx, configstore.ScopeServer, e.Key)
			if err != nil {
				if !errors.Is(err, configstore.ErrDisabled) {
					v.Error = "the stored value cannot be read: " + err.Error()
				} else {
					v.Error = "the stored value cannot be read: configuration storage is disabled"
				}
			} else if e.Secret {
				v.LengthClass = lengthClass(len(val))
			} else {
				s := val
				v.Value = &s
			}
			return v
		}
		base := r.baseEnv(e.Key)
		if base != "" {
			v.Source, v.Set = "env", true
		} else {
			v.Source = "unset"
		}
		if e.Secret {
			if base != "" {
				v.LengthClass = lengthClass(len(base))
			}
		} else if _, err := e.Check(base); base != "" && err != nil {
			// Never echo a deploy value that breaks its own rule (it may carry userinfo or a query).
			v.Error = "the deploy env value does not pass this setting's rule (" + err.Error() + ")"
		} else {
			s := base
			v.Value = &s
		}
		return v
	}
	for _, e := range entries {
		listed[e.Key] = true
		labels[e.Key] = e.Label
		byGroup[e.Group] = append(byGroup[e.Group], view(e))
	}
	// Tokens of hosts that are no longer listed: shown so they can be cleared.
	for _, m := range metaList {
		if listed[m.Key] || !configstore.IsHostTokenKey(m.Key) {
			continue
		}
		e := configstore.Entry{Key: m.Key, Group: "git", Label: "Token of a host no longer listed (" + m.Key + ")", Secret: true}
		v := view(e)
		v.Orphan = true
		labels[m.Key] = e.Label
		byGroup["git"] = append(byGroup["git"], v)
	}
	for _, g := range configstore.Groups {
		keys := byGroup[g.ID]
		if keys == nil {
			keys = []configKeyView{}
		}
		out.Groups = append(out.Groups, configGroupView{ID: g.ID, Label: g.Label, Status: r.groupStatus(ctx, g.ID), Keys: keys})
	}
	for _, k := range boot.Pending(metaList) {
		label := labels[k]
		if label == "" {
			label = k
		}
		out.Pending = append(out.Pending, configPendingKey{Key: k, Label: label})
	}
	out.PendingRestart = len(out.Pending)
	return out, nil
}

func (r *Router) writeConfig(w http.ResponseWriter, req *http.Request, status int) {
	resp, err := r.buildConfig(req.Context(), req)
	if err != nil {
		log.Printf("config: build: %v", errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, status, resp)
}

// errSummary keeps a driver error short in the log; values never reach these errors.
func errSummary(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func (r *Router) handleConfig(w http.ResponseWriter, req *http.Request) {
	if r.getDB() == nil {
		writeCodedError(w, http.StatusServiceUnavailable, "unavailable", "database unavailable")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(req.URL.Path, "/api/config"), "/")
	switch {
	case rest == "":
		if req.Method != http.MethodGet {
			writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		if !canReadConfig(req) {
			writeCodedError(w, http.StatusForbidden, "forbidden", "only Admin or DevOps can see the configuration")
			return
		}
		r.writeConfig(w, req, http.StatusOK)
	case rest == "audit":
		r.handleConfigAudit(w, req)
	case strings.HasPrefix(rest, "test/") && !strings.Contains(strings.TrimPrefix(rest, "test/"), "/"):
		r.handleConfigTest(w, req, strings.TrimPrefix(rest, "test/"))
	case !strings.Contains(rest, "/"):
		r.handleConfigKey(w, req, rest)
	default:
		writeCodedError(w, http.StatusNotFound, "not_found", "not found")
	}
}

func (r *Router) handleConfigKey(w http.ResponseWriter, req *http.Request, key string) {
	if req.Method != http.MethodPut && req.Method != http.MethodDelete {
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can change configuration")
		return
	}
	if !r.configEnabled() {
		writeCodedError(w, http.StatusConflict, "storage_disabled", "configuration storage is off: set "+configstore.EnvKey+" in the deploy env and redeploy")
		return
	}
	ctx := req.Context()
	hostsValue, _ := r.configuredValue(ctx, "QA_GIT_HOSTS")
	entry, known := configstore.Lookup(key, hostsValue)
	if req.Method == http.MethodDelete {
		// A token of a host no longer listed may still be cleared.
		if !known && !configstore.IsHostTokenKey(key) {
			writeCodedError(w, http.StatusNotFound, "unknown_key", "not an editable setting")
			return
		}
		if _, err := r.config.store.Delete(ctx, configstore.ScopeServer, key, configActor(req), key); err != nil {
			log.Printf("config: clear %s: %v", key, errSummary(err))
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		r.writeConfig(w, req, http.StatusOK)
		return
	}
	if !known {
		writeCodedError(w, http.StatusNotFound, "unknown_key", "not an editable setting")
		return
	}
	var body struct {
		Value *string `json:"value"`
	}
	if !decodeStrictJSON(w, req, 16<<10, &body) {
		return
	}
	if body.Value == nil {
		writeCodedError(w, http.StatusBadRequest, "invalid", "value is required")
		return
	}
	val, err := entry.Check(*body.Value)
	if err != nil {
		writeCodedError(w, http.StatusBadRequest, "invalid", entry.Label+" "+err.Error())
		return
	}
	if msg := r.crossFieldProblem(ctx, key, val); msg != "" {
		writeCodedError(w, http.StatusBadRequest, "invalid", msg)
		return
	}
	if err := r.config.store.Put(ctx, configstore.ScopeServer, key, val, configActor(req), configstore.ActionSet, key); err != nil {
		log.Printf("config: set %s: %v", key, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	r.writeConfig(w, req, http.StatusOK)
}

// crossFieldProblem applies the boot-time rules that tie two GAOS tokens together, so a saved
// value never switches a feature off silently after the restart (main.go checks the same).
func (r *Router) crossFieldProblem(ctx context.Context, key, val string) string {
	differ := map[string][]string{
		"GAOS_API_TOKEN":       {"GAOS_INBOUND_TOKEN", "RESULTS_INGEST_TOKEN"},
		"GAOS_INBOUND_TOKEN":   {"GAOS_API_TOKEN", "RESULTS_INGEST_TOKEN"},
		"RESULTS_INGEST_TOKEN": {"GAOS_API_TOKEN", "GAOS_INBOUND_TOKEN"},
	}
	for _, other := range differ[key] {
		if ov, _ := r.configuredValue(ctx, other); ov != "" && ov == val {
			e, _ := configstore.Lookup(other, "")
			return "must differ from the " + e.Label
		}
	}
	return ""
}

func (r *Router) handleConfigAudit(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !canReadConfig(req) {
		writeCodedError(w, http.StatusForbidden, "forbidden", "only Admin or DevOps can see the configuration history")
		return
	}
	scope := req.URL.Query().Get("scope")
	if scope != "" && scope != configstore.ScopeServer {
		id, err := strconv.Atoi(strings.TrimPrefix(scope, "product:"))
		if !strings.HasPrefix(scope, "product:") || err != nil || id <= 0 {
			writeCodedError(w, http.StatusBadRequest, "invalid", "scope must be server or product:<id>")
			return
		}
	}
	limit, _ := strconv.Atoi(req.URL.Query().Get("limit"))
	st := r.config.store
	if st == nil {
		st = &configstore.Store{DB: r.getDB()}
	}
	entries, err := st.Audit(req.Context(), scope, limit)
	if err != nil {
		log.Printf("config: audit: %v", errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

// ---- test ----

type configTestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

func (r *Router) handleConfigTest(w http.ResponseWriter, req *http.Request, group string) {
	if req.Method != http.MethodPost {
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can test configuration")
		return
	}
	var body struct {
		Values map[string]string `json:"values"`
		Host   string            `json:"host"`
	}
	if !decodeStrictJSON(w, req, 32<<10, &body) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), configTestTimeout)
	defer cancel()
	hostsValue, _ := r.configuredValue(ctx, "QA_GIT_HOSTS")
	// Every candidate must be a key of the group and pass its validator.
	cand := map[string]string{}
	for k, v := range body.Values {
		e, ok := configstore.Lookup(k, hostsValue)
		if !ok || e.Group != group {
			writeCodedError(w, http.StatusBadRequest, "invalid", k+" is not a setting of this group")
			return
		}
		cv, err := e.Check(v)
		if err != nil {
			writeCodedError(w, http.StatusBadRequest, "invalid", e.Label+" "+err.Error())
			return
		}
		cand[k] = cv
	}
	pick := func(k string) string {
		if v, ok := cand[k]; ok {
			return v
		}
		v, _ := r.configuredValue(ctx, k)
		return v
	}
	var res configTestResult
	switch group {
	case "gaos":
		// A stored token is only ever sent to the configured URL (section 9: no exfiltration).
		if u, ok := cand["GAOS_API_URL"]; ok {
			cfgURL, _ := r.configuredValue(ctx, "GAOS_API_URL")
			if _, tokGiven := cand["GAOS_API_TOKEN"]; u != cfgURL && !tokGiven {
				writeCodedError(w, http.StatusBadRequest, "token_required", "to test another GAOS URL, enter the token for it too")
				return
			}
		}
		probe := r.config.probeGAOS
		if probe == nil {
			probe = func(ctx context.Context, u, t string) (bool, string) {
				return gaossync.Probe(ctx, u, t, configTestTimeout)
			}
		}
		res.OK, res.Message = probe(ctx, pick("GAOS_API_URL"), pick("GAOS_API_TOKEN"))
	case "git":
		host := strings.ToLower(strings.TrimSpace(body.Host))
		key := "GH_TOKEN"
		if host != "github.com" {
			hosts, _ := repopool.ParseGitHosts(pick("QA_GIT_HOSTS"))
			found := false
			for _, h := range hosts {
				found = found || h == host
			}
			if !found {
				writeCodedError(w, http.StatusBadRequest, "invalid", "host must be github.com or one of the configured git hosts")
				return
			}
			key = repopool.TokenEnvName(host)
		}
		for k := range cand {
			if k != key && k != "QA_GIT_HOSTS" {
				writeCodedError(w, http.StatusBadRequest, "invalid", k+" does not belong to host "+host)
				return
			}
		}
		token := pick(key)
		if token == "" {
			res.Message = "no token is set for " + host
			break
		}
		repoURL := r.firstRepoOnHost(ctx, host)
		if repoURL == "" {
			res.Message = "no product repository on this host to test against"
			break
		}
		probe := r.config.probeGit
		if probe == nil {
			probe = func(ctx context.Context, h, t, u string) error {
				return repopool.ProbeToken(ctx, h, t, u, configTestTimeout)
			}
		}
		if err := probe(ctx, host, token, repoURL); err != nil {
			res.Message = err.Error()
		} else {
			res.OK, res.Message = true, "git could read a product repository on "+host+" with this token"
		}
	case "ai":
		if r.aiProfiles != nil && cand["AI_MANAGER_URL"] == "" {
			if p, creds, err := r.aiProfiles.GetWithCredentials(ctx, ""); err == nil && p.BaseURL != "" {
				pr := ai.ProbeProfile(ctx, p, creds, r.aiProfiles.AllowPrivateURLs())
				res.OK = pr.OK
				res.Message = fmt.Sprintf("Active AI profile %q: %s", p.Name, pr.Message)
				break
			}
		}
		base := strings.TrimRight(pick("AI_MANAGER_URL"), "/")
		if base == "" {
			res.Message = "ai-manager URL is not set"
			break
		}
		probe := r.config.probeHTTP
		if probe == nil {
			probe = probeHTTP
		}
		if code, err := probe(ctx, base+"/v1/health", ""); err != nil {
			res.Message = "ai-manager " + err.Error()
		} else if code != http.StatusOK {
			res.Message = fmt.Sprintf("ai-manager answered HTTP %d", code)
		} else {
			res.OK, res.Message = true, "ai-manager answered its health check (the login id and secret key are checked on the first real call)"
		}
	case "executor":
		// A stored token is only sent to the configured URL (section 9).
		if u, ok := cand["PLAYWRIGHT_EXECUTOR_URL"]; ok {
			cfgURL, _ := r.configuredValue(ctx, "PLAYWRIGHT_EXECUTOR_URL")
			if _, tokGiven := cand["PLAYWRIGHT_EXECUTOR_TOKEN"]; u != cfgURL && !tokGiven {
				writeCodedError(w, http.StatusBadRequest, "token_required", "to test another executor URL, enter the token for it too")
				return
			}
		}
		base := strings.TrimRight(pick("PLAYWRIGHT_EXECUTOR_URL"), "/")
		if base == "" {
			res.Message = "playwright-executor URL is not set"
			break
		}
		probe := r.config.probeHTTP
		if probe == nil {
			probe = probeHTTP
		}
		// An unknown run id: 404 means the token was accepted, 401 that it was refused.
		code, err := probe(ctx, base+"/v1/runs/qa-config-probe", pick("PLAYWRIGHT_EXECUTOR_TOKEN"))
		switch {
		case err != nil:
			res.Message = "playwright-executor " + err.Error()
		case code == http.StatusNotFound:
			res.OK, res.Message = true, "playwright-executor accepted the token"
		case code == http.StatusUnauthorized:
			res.Message = "playwright-executor refused the token"
		default:
			res.Message = fmt.Sprintf("playwright-executor answered HTTP %d", code)
		}
	default:
		writeCodedError(w, http.StatusBadRequest, "not_testable", "this group has no test")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// probeHTTP is one GET with an optional bearer; the error names the outcome, never the URL.
func probeHTTP(ctx context.Context, rawURL, bearer string) (int, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, errors.New("URL is not valid")
	}
	if bearer != "" {
		hreq.Header.Set("Authorization", "Bearer "+bearer)
	}
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(hreq)
	if err != nil {
		if ctx.Err() != nil {
			return 0, errors.New("did not answer in time")
		}
		return 0, errors.New("could not be reached")
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// firstRepoOnHost is the first https product repo URL on host ("" when none).
func (r *Router) firstRepoOnHost(ctx context.Context, host string) string {
	d := r.getDB()
	if d == nil {
		return ""
	}
	rows, err := d.Query(ctx, `SELECT repo_url FROM product_repos ORDER BY id`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var u string
		if rows.Scan(&u) != nil || !strings.HasPrefix(strings.ToLower(u), "https://") {
			continue
		}
		// The URL's own host, so a host added since the last start can be tested too.
		if pu, err := url.Parse(u); err == nil && strings.EqualFold(pu.Hostname(), host) {
			return u
		}
	}
	return ""
}

// ---- restart ----

type activeJob struct {
	ID        string     `json:"id"`
	Type      string     `json:"type"`
	Status    string     `json:"status"`
	ProductID int        `json:"product_id,omitempty"`
	CaseCode  string     `json:"case_code,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

func (r *Router) activeJobs(ctx context.Context) []activeJob {
	out := []activeJob{}
	d := r.getDB()
	if d == nil {
		return out
	}
	rows, err := d.Query(ctx, `SELECT id, type, status, COALESCE(CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED), 0),
		COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.case_code')), ''), COALESCE(started_at, created_at)
		FROM job_runs WHERE status IN ('queued','running') ORDER BY created_at LIMIT 50`)
	if err != nil {
		log.Printf("config: active jobs: %v", errSummary(err))
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var j activeJob
		var started time.Time
		if rows.Scan(&j.ID, &j.Type, &j.Status, &j.ProductID, &j.CaseCode, &started) == nil {
			j.StartedAt = &started
			out = append(out, j)
		}
	}
	return out
}

func (r *Router) pendingKeys(ctx context.Context) ([]configPendingKey, error) {
	out := []configPendingKey{}
	st := r.config.store
	if st == nil || st.DB == nil {
		return out, nil
	}
	list, err := st.List(ctx, configstore.ScopeServer)
	if err != nil {
		return nil, err
	}
	hostsValue, _ := r.configuredValue(ctx, "QA_GIT_HOSTS")
	for _, k := range r.config.boot.Pending(list) {
		label := k
		if e, ok := configstore.Lookup(k, hostsValue); ok {
			label = e.Label
		}
		out = append(out, configPendingKey{Key: k, Label: label})
	}
	return out, nil
}

func (r *Router) handleAdminRestart(w http.ResponseWriter, req *http.Request) {
	if r.getDB() == nil {
		writeCodedError(w, http.StatusServiceUnavailable, "unavailable", "database unavailable")
		return
	}
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can restart the server")
		return
	}
	ctx := req.Context()
	bootID := ""
	if r.config.boot != nil {
		bootID = r.config.boot.BootID
	}
	switch req.URL.Path {
	case "/api/admin/restart/preview":
		if req.Method != http.MethodGet {
			writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		pend, err := r.pendingKeys(ctx)
		if err != nil {
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"boot_id": bootID, "pending": pend, "active_jobs": r.activeJobs(ctx),
			"restarting": r.config.restarting.Load(), "available": r.config.restart != nil})
	case "/api/admin/restart":
		if req.Method != http.MethodPost {
			writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		var body struct {
			Confirm string `json:"confirm"`
			Force   bool   `json:"force"`
		}
		if !decodeStrictJSON(w, req, 1<<10, &body) {
			return
		}
		if strings.TrimSpace(strings.ToLower(body.Confirm)) != "restart" {
			writeCodedError(w, http.StatusBadRequest, "confirm_required", `type "restart" to confirm`)
			return
		}
		if r.config.restart == nil {
			writeCodedError(w, http.StatusServiceUnavailable, "unavailable", "this process cannot restart itself")
			return
		}
		pend, err := r.pendingKeys(ctx)
		if err != nil {
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		if len(pend) == 0 && !body.Force {
			writeCodedError(w, http.StatusConflict, "nothing_pending", "no saved change is waiting for a restart")
			return
		}
		if !r.config.restarting.CompareAndSwap(false, true) {
			writeCodedError(w, http.StatusConflict, "restarting", "a restart is already under way")
			return
		}
		st := r.config.store
		if st == nil {
			st = &configstore.Store{DB: r.getDB()}
		}
		actor := configActor(req)
		if err := st.RecordRestart(ctx, actor); err != nil {
			r.config.restarting.Store(false)
			log.Printf("config: restart audit: %v", errSummary(err))
			writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		}
		jobs := r.activeJobs(ctx)
		log.Printf("config: restart requested by %s (%d pending changes, %d active jobs)", actor.Name, len(pend), len(jobs))
		writeJSON(w, http.StatusAccepted, map[string]any{"boot_id": bootID, "active_jobs": len(jobs), "pending": len(pend)})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		hook := r.config.restart
		go func() {
			time.Sleep(restartDelay)
			hook()
		}()
	default:
		writeCodedError(w, http.StatusNotFound, "not_found", "not found")
	}
}
