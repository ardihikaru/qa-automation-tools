package api

// ROLE_LOGIN_CREDENTIALS.md: the automation repo's per-role login accounts of a product, sealed
// as one JSON document (scope product:<id>, k role_credentials) and added to params.env as
// QA_ROLE_<ROLE>_USERNAME / _PASSWORD on top of a usable runner env at every case_run submit.
//
//	GET    /api/products/{id}/role-credentials                   Admin, DevOps (passwords never returned)
//	POST   /api/products/{id}/role-credentials                   real Admin {role, username, password, version}
//	PUT    /api/products/{id}/role-credentials/{role}            real Admin {username, password?, version}
//	DELETE /api/products/{id}/role-credentials/{role}?version=   real Admin
//	DELETE /api/products/{id}/role-credentials?version=          real Admin (whole set)

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

// Delivery states of the role credentials (decision 4 and 6).
const (
	roleDeliveryOK               = "ok"
	roleDeliveryNone             = "none"
	roleDeliveryNoRunnerEnv      = "no_runner_env"
	roleDeliveryRunnerUnreadable = "runner_env_unreadable"
	roleDeliveryOverLimit        = "over_limit"
)

type roleCredView struct {
	Role        string `json:"role"`
	Username    string `json:"username"`
	PasswordSet bool   `json:"password_set"`
	EnvUsername string `json:"env_username"`
	EnvPassword string `json:"env_password"`
}

type automationRepoRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type roleCredentialsView struct {
	Stored          bool               `json:"stored"`
	StorageEnabled  bool               `json:"storage_enabled"`
	CanEdit         bool               `json:"can_edit"`
	ReadOnlyReason  string             `json:"read_only_reason"`
	Version         string             `json:"version"`
	UpdatedBy       string             `json:"updated_by,omitempty"`
	UpdatedAt       *time.Time         `json:"updated_at,omitempty"`
	Error           string             `json:"error,omitempty"`
	AutomationRepo  *automationRepoRef `json:"automation_repo"`
	Delivery        string             `json:"delivery"`
	DeliveryMessage string             `json:"delivery_message"`
	Clashes         []string           `json:"clashes"`
	Roles           []roleCredView     `json:"roles"`
}

// loadRoleCredentials opens a product's stored role credentials. stored is false when there is no
// row; version is the row's Meta.Version ("" when there is none).
func (r *Router) loadRoleCredentials(ctx context.Context, pid int) (rc configstore.RoleCredentials, stored bool, version string, err error) {
	st := r.config.store
	if st == nil || st.DB == nil {
		return rc, false, "", nil
	}
	metas, err := st.List(ctx, configstore.ProductScope(pid))
	if err != nil {
		return rc, false, "", err
	}
	for _, m := range metas {
		if m.Key == configstore.RoleCredentialsKey {
			stored, version = true, m.Version
		}
	}
	if !stored {
		return rc, false, "", nil
	}
	plain, err := st.Get(ctx, configstore.ProductScope(pid), configstore.RoleCredentialsKey)
	if errors.Is(err, configstore.ErrNotFound) {
		return rc, false, "", nil
	}
	if err != nil {
		return rc, true, version, err
	}
	rc, err = configstore.ParseRoleCredentials(plain)
	return rc, true, version, err
}

// roleDelivery decides what submit sends (shared by withRunnerEnv and the view). runnerStored and
// runnerErr describe the runner env; base is its readable content. It returns the delivery state,
// a value-free message, and the combined env when the state is ok.
func roleDelivery(rc configstore.RoleCredentials, base configstore.RunnerEnv, runnerStored bool, runnerErr error) (string, string, configstore.RunnerEnv) {
	if len(rc.Roles) == 0 {
		return roleDeliveryNone, "", base
	}
	if !runnerStored {
		return roleDeliveryNoRunnerEnv, "role credentials not sent: the runner env is not stored in the app (import the host env file into the runner env first)", base
	}
	if runnerErr != nil {
		return roleDeliveryRunnerUnreadable, "role credentials not sent: the runner env stored in the app cannot be read", base
	}
	combined := rc.Combine(base)
	if err := combined.Validate(); err != nil {
		return roleDeliveryOverLimit, "role credentials not sent: " + err.Error(), base
	}
	return roleDeliveryOK, "", combined
}

func (r *Router) roleCredentialsView(ctx context.Context, req *http.Request, pid int) (roleCredentialsView, error) {
	v := roleCredentialsView{StorageEnabled: r.configEnabled(), ReadOnlyReason: r.readOnlyReason(req), Clashes: []string{}, Roles: []roleCredView{}, Delivery: roleDeliveryNone}
	v.CanEdit = v.ReadOnlyReason == ""
	repo, err := loadAutomationRepo(ctx, r.getDB(), pid)
	if err != nil {
		return v, err
	}
	if repo != nil {
		v.AutomationRepo = &automationRepoRef{ID: int64(repo.ID), Name: repo.Name}
	}
	if st := r.config.store; st != nil && st.DB != nil {
		metas, err := st.List(ctx, configstore.ProductScope(pid))
		if err != nil {
			return v, err
		}
		for _, m := range metas {
			if m.Key == configstore.RoleCredentialsKey {
				v.Stored, v.Version, v.UpdatedBy = true, m.Version, m.UpdatedBy
				t := m.UpdatedAt
				v.UpdatedAt = &t
			}
		}
	}
	runner, runnerStored, runnerErr := r.loadRunnerEnv(ctx, pid)
	if runnerErr == nil {
		v.Clashes = configstore.RoleClashes(runner)
	}
	if !v.Stored {
		return v, nil
	}
	rc, _, _, err := r.loadRoleCredentials(ctx, pid)
	if err != nil {
		v.Error = "the stored role credentials cannot be read (" + err.Error() + "); they are not sent to runs"
		return v, nil
	}
	for _, c := range rc.Roles {
		u, p := configstore.RoleEnvNames(c.Role)
		v.Roles = append(v.Roles, roleCredView{Role: c.Role, Username: c.Username, PasswordSet: c.Password != "", EnvUsername: u, EnvPassword: p})
	}
	v.Delivery, v.DeliveryMessage, _ = roleDelivery(rc, runner, runnerStored, runnerErr)
	return v, nil
}

func (r *Router) writeRoleCredentials(w http.ResponseWriter, req *http.Request, pid int, status int) {
	v, err := r.roleCredentialsView(req.Context(), req, pid)
	if err != nil {
		log.Printf("role credentials: view product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, status, v)
}

func (r *Router) handleRoleCredentials(w http.ResponseWriter, req *http.Request, pid int, sub []string) {
	ctx := req.Context()
	var exists int
	if err := r.getDB().QueryRow(ctx, `SELECT COUNT(*) FROM products WHERE id = ?`, pid).Scan(&exists); err != nil || exists == 0 {
		writeCodedError(w, http.StatusNotFound, "not_found", "product not found")
		return
	}
	if len(sub) > 1 {
		writeCodedError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	role := ""
	if len(sub) == 1 {
		role = sub[0]
		if configstore.CheckRoleName(role) != nil {
			writeCodedError(w, http.StatusNotFound, "not_found", "role not found")
			return
		}
	}
	switch {
	case req.Method == http.MethodGet && role == "":
		if !canReadConfig(req) {
			writeCodedError(w, http.StatusForbidden, "forbidden", "only Admin or DevOps can see the login credentials")
			return
		}
		r.writeRoleCredentials(w, req, pid, http.StatusOK)
		return
	case req.Method == http.MethodPost && role == "",
		req.Method == http.MethodPut && role != "",
		req.Method == http.MethodDelete:
	default:
		writeCodedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	if !realAdmin(req) {
		writeCodedError(w, http.StatusForbidden, "real_admin_only", "only an Admin acting as itself can change the login credentials")
		return
	}
	if !r.configEnabled() {
		writeCodedError(w, http.StatusConflict, "storage_disabled", "configuration storage is off: set "+configstore.EnvKey+" in the deploy env and redeploy")
		return
	}
	scope := configstore.ProductScope(pid)
	current, stored, _, loadErr := r.loadRoleCredentials(ctx, pid)

	if req.Method == http.MethodDelete {
		want := req.URL.Query().Get("version")
		if role == "" {
			// Whole set. An unreadable row can always be dropped (so an Admin can start over).
			var err error
			switch {
			case !stored:
				r.writeRoleCredentials(w, req, pid, http.StatusOK)
				return
			case loadErr != nil:
				_, err = r.config.store.Delete(ctx, scope, configstore.RoleCredentialsKey, configActor(req), configstore.RoleCredentialsKey)
			default:
				err = r.config.store.DeleteIfVersion(ctx, scope, configstore.RoleCredentialsKey, want, configActor(req), configstore.RoleCredentialsKey)
			}
			r.finishRoleWrite(w, req, pid, err)
			return
		}
		if loadErr != nil {
			writeCodedError(w, http.StatusConflict, "unreadable", "the stored login credentials cannot be read: delete the whole set to start over")
			return
		}
		i := current.Find(role)
		if i < 0 {
			writeCodedError(w, http.StatusNotFound, "not_found", "role "+role+" is not configured")
			return
		}
		next := configstore.RoleCredentials{Roles: append(append([]configstore.RoleCredential{}, current.Roles[:i]...), current.Roles[i+1:]...)}
		auditKey := configstore.RoleCredentialsKey + ":" + role
		var err error
		if len(next.Roles) == 0 {
			err = r.config.store.DeleteIfVersion(ctx, scope, configstore.RoleCredentialsKey, want, configActor(req), auditKey)
		} else {
			err = r.putRoleCredentials(ctx, req, pid, next, want, configstore.ActionClear, auditKey)
		}
		r.finishRoleWrite(w, req, pid, err)
		return
	}

	// POST and PUT.
	if loadErr != nil {
		writeCodedError(w, http.StatusConflict, "unreadable", "the stored login credentials cannot be read: delete the whole set to start over")
		return
	}
	repo, err := loadAutomationRepo(ctx, r.getDB(), pid)
	if err != nil {
		log.Printf("role credentials: automation repo of product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	if repo == nil {
		writeCodedError(w, http.StatusConflict, "no_automation_repo", "this product has no automation repo")
		return
	}
	next := configstore.RoleCredentials{Roles: append([]configstore.RoleCredential{}, current.Roles...)}
	var want string
	if req.Method == http.MethodPost {
		var body struct {
			Role     string `json:"role"`
			Username string `json:"username"`
			Password string `json:"password"`
			Version  string `json:"version"`
		}
		if !decodeStrictJSON(w, req, 16<<10, &body) {
			return
		}
		if err := configstore.CheckRoleName(body.Role); err != nil {
			writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		if next.Find(body.Role) >= 0 {
			writeCodedError(w, http.StatusConflict, "exists", "role "+body.Role+" is already configured")
			return
		}
		role, want = body.Role, body.Version
		next.Roles = append(next.Roles, configstore.RoleCredential{Role: body.Role, Username: body.Username, Password: body.Password})
	} else {
		var body struct {
			Username string  `json:"username"`
			Password *string `json:"password"`
			Version  string  `json:"version"`
		}
		if !decodeStrictJSON(w, req, 16<<10, &body) {
			return
		}
		i := next.Find(role)
		if i < 0 {
			writeCodedError(w, http.StatusNotFound, "not_found", "role "+role+" is not configured")
			return
		}
		want = body.Version
		next.Roles[i].Username = body.Username
		if body.Password != nil {
			next.Roles[i].Password = *body.Password
		}
	}
	if !stored {
		want = "" // no row yet: PutIfVersion inserts and refuses if one appeared meanwhile
	} else if want == "" {
		writeCodedError(w, http.StatusConflict, "stale", "the login credentials changed since they were read: reload and retry")
		return
	}
	if err := next.Validate(); err != nil {
		writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	// Limits on the combined map (decision 6); without a usable runner env the roles are checked alone.
	runner, runnerStored, runnerErr := r.loadRunnerEnv(ctx, pid)
	if !runnerStored || runnerErr != nil {
		runner = configstore.RunnerEnv{}
	}
	if err := next.Combine(runner).Validate(); err != nil {
		writeCodedError(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	err = r.putRoleCredentials(ctx, req, pid, next, want, configstore.ActionSet, configstore.RoleCredentialsKey+":"+role)
	status := http.StatusOK
	if req.Method == http.MethodPost && err == nil {
		status = http.StatusCreated
	}
	if err != nil {
		r.finishRoleWrite(w, req, pid, err)
		return
	}
	r.writeRoleCredentials(w, req, pid, status)
}

func (r *Router) putRoleCredentials(ctx context.Context, req *http.Request, pid int, next configstore.RoleCredentials, version, action, auditKey string) error {
	doc, err := next.Marshal()
	if err != nil {
		return err
	}
	return r.config.store.PutIfVersion(ctx, configstore.ProductScope(pid), configstore.RoleCredentialsKey, doc, version, configActor(req), action, auditKey)
}

func (r *Router) finishRoleWrite(w http.ResponseWriter, req *http.Request, pid int, err error) {
	switch {
	case errors.Is(err, configstore.ErrStale):
		writeCodedError(w, http.StatusConflict, "stale", "the login credentials changed since they were read: reload and retry")
	case err != nil:
		log.Printf("role credentials: save product %d: %v", pid, errSummary(err))
		writeCodedError(w, http.StatusInternalServerError, "internal", "internal error")
	default:
		r.writeRoleCredentials(w, req, pid, http.StatusOK)
	}
}

// addRoleCredentials sets the role variables on top of a usable runner env (decisions 4–6). env is
// the runner env map withRunnerEnv is about to send (nil when none); warn never gets a value.
func (r *Router) addRoleCredentials(ctx context.Context, pid int, base configstore.RunnerEnv, runnerStored bool, runnerErr error, params map[string]interface{}, warn func(msg string)) {
	rc, stored, _, err := r.loadRoleCredentials(ctx, pid)
	if !stored {
		return
	}
	if err != nil {
		if warn != nil {
			warn("the role credentials stored in the app could not be read (" + err.Error() + "); not sent")
		}
		return
	}
	state, msg, combined := roleDelivery(rc, base, runnerStored, runnerErr)
	switch state {
	case roleDeliveryOK:
		params["env"] = combined.Map()
	case roleDeliveryNone:
	default:
		if warn != nil {
			warn(msg)
		}
	}
}
