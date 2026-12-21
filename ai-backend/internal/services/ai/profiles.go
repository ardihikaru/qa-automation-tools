package ai

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

const (
	// ProfileGatewayAIManager is the ai-manager REST gateway contract.
	ProfileGatewayAIManager = "ai-manager"
	// ProfileAuthBasic uses HTTP Basic Auth (login_id:secret_key).
	ProfileAuthBasic = "basic"
	// ProfileAuthBearer uses HTTP Bearer token authentication.
	ProfileAuthBearer = "bearer"
	// ProfileAuthNone sends no Authorization header.
	ProfileAuthNone = "none"

	TierHeavy    = "heavy"
	TierStandard = "standard"

	FallbackQuota       = "quota"
	FallbackUnavailable = "unavailable"

	maxProfilesPerDeployment = 20
	maxChainSteps            = 8
	profileScope             = "ai_profile"
)

var (
	ErrProfileNotFound    = errors.New("AI profile not found")
	ErrCannotDeleteDefault = errors.New("cannot delete the active default AI profile; set another profile as default first")
	ErrSecretRequiredOnURL = errors.New("changing the gateway URL or auth type requires entering fresh credentials")
	profileIDRe           = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
)

// FallbackStep is one ordered target in an AI profile's fallback chain.
// Each step supports a tier pair: HeavyModel (e.g. Opus/Neon) and StandardModel (e.g. Sonnet/Argon).
type FallbackStep struct {
	Provider      string   `json:"provider"`
	HeavyModel    string   `json:"heavy_model,omitempty"`
	StandardModel string   `json:"standard_model,omitempty"`
	FallbackOn    []string `json:"fallback_on,omitempty"`
}

// ModelForTier returns the model configured for tier ("heavy" or "standard"), falling back to the
// other slot if only one is set, or "" (upstream default) if neither is set.
func (s FallbackStep) ModelForTier(tier string) string {
	if strings.EqualFold(strings.TrimSpace(tier), TierStandard) {
		if s.StandardModel != "" {
			return s.StandardModel
		}
		return s.HeavyModel
	}
	if s.HeavyModel != "" {
		return s.HeavyModel
	}
	return s.StandardModel
}

// ShouldFallback reports whether this step should advance on the given failure kind ("quota" or "unavailable").
func (s FallbackStep) ShouldFallback(kind string) bool {
	if len(s.FallbackOn) == 0 {
		return kind == FallbackQuota || kind == FallbackUnavailable
	}
	for _, f := range s.FallbackOn {
		if strings.EqualFold(f, kind) {
			return true
		}
	}
	return false
}

// ProfileCredentials holds decrypted credentials in memory only; never serialized to API responses.
type ProfileCredentials struct {
	LoginID     string `json:"login_id,omitempty"`
	SecretKey   string `json:"secret_key,omitempty"`
	BearerToken string `json:"bearer_token,omitempty"`
}

// Empty reports whether no secret material is set.
func (c ProfileCredentials) Empty() bool {
	return strings.TrimSpace(c.LoginID) == "" &&
		strings.TrimSpace(c.SecretKey) == "" &&
		strings.TrimSpace(c.BearerToken) == ""
}

// Profile is a named AI gateway connection + ordered tier-pair fallback chain.
// Secrets are never exposed on this struct's JSON output.
type Profile struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Description   string         `json:"description,omitempty"`
	GatewayType   string         `json:"gateway_type"`
	BaseURL       string         `json:"base_url"`
	AuthType      string         `json:"auth_type"`
	HasSecret     bool           `json:"has_secret"`
	DefaultTier   string         `json:"default_tier"`
	Chain         []FallbackStep `json:"chain"`
	IsDefault     bool           `json:"is_default"`
	UpdatedBy     string         `json:"updated_by,omitempty"`
	UpdatedByName string         `json:"updated_by_name,omitempty"`
	UpdatedAt     time.Time      `json:"updated_at,omitempty"`
}

// ProfileInput is the create/update payload accepted by the API and boot seeder.
type ProfileInput struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	GatewayType string             `json:"gateway_type"`
	BaseURL     string             `json:"base_url"`
	AuthType    string             `json:"auth_type"`
	Credentials ProfileCredentials `json:"credentials"`
	DefaultTier string             `json:"default_tier"`
	Chain       []FallbackStep     `json:"chain"`
	IsDefault   bool               `json:"is_default"`
}

// NormalizeAndValidate cleans up whitespace, normalizes defaults, and validates all fields.
func (in *ProfileInput) NormalizeAndValidate(allowPrivateURLs bool) error {
	in.ID = strings.ToLower(strings.TrimSpace(in.ID))
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.GatewayType = strings.ToLower(strings.TrimSpace(in.GatewayType))
	if in.GatewayType == "" {
		in.GatewayType = ProfileGatewayAIManager
	}
	in.AuthType = strings.ToLower(strings.TrimSpace(in.AuthType))
	if in.AuthType == "" {
		in.AuthType = ProfileAuthBasic
	}
	in.DefaultTier = strings.ToLower(strings.TrimSpace(in.DefaultTier))
	if in.DefaultTier == "" {
		in.DefaultTier = TierHeavy
	}
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")

	if in.ID == "" {
		in.ID = slugifyProfileID(in.Name)
	}
	if !profileIDRe.MatchString(in.ID) {
		return fmt.Errorf("profile id must be lowercase letters, digits, and hyphens (1–48 chars)")
	}
	if in.Name == "" || len(in.Name) > 120 {
		return fmt.Errorf("profile name is required (at most 120 characters)")
	}
	if len(in.Description) > 500 {
		return fmt.Errorf("description must be at most 500 characters")
	}
	if in.GatewayType != ProfileGatewayAIManager {
		return fmt.Errorf("unsupported gateway_type %q (currently supported: %q)", in.GatewayType, ProfileGatewayAIManager)
	}
	if err := ValidateGatewayURL(in.BaseURL, allowPrivateURLs); err != nil {
		return err
	}
	switch in.AuthType {
	case ProfileAuthBasic, ProfileAuthBearer, ProfileAuthNone:
	default:
		return fmt.Errorf("auth_type must be basic, bearer, or none")
	}
	if in.DefaultTier != TierHeavy && in.DefaultTier != TierStandard {
		return fmt.Errorf("default_tier must be heavy or standard")
	}
	if len(in.Chain) == 0 {
		return fmt.Errorf("fallback chain must have at least one step")
	}
	if len(in.Chain) > maxChainSteps {
		return fmt.Errorf("fallback chain may have at most %d steps", maxChainSteps)
	}
	for i := range in.Chain {
		st := &in.Chain[i]
		st.Provider = strings.TrimSpace(st.Provider)
		st.HeavyModel = strings.TrimSpace(st.HeavyModel)
		st.StandardModel = strings.TrimSpace(st.StandardModel)
		if st.Provider == "" || len(st.Provider) > 64 {
			return fmt.Errorf("step %d: provider is required (at most 64 characters)", i+1)
		}
		if len(st.FallbackOn) == 0 {
			st.FallbackOn = []string{FallbackQuota, FallbackUnavailable}
		} else {
			clean := make([]string, 0, len(st.FallbackOn))
			for _, f := range st.FallbackOn {
				f = strings.ToLower(strings.TrimSpace(f))
				if f != FallbackQuota && f != FallbackUnavailable {
					return fmt.Errorf("step %d: fallback_on only allows %q and %q", i+1, FallbackQuota, FallbackUnavailable)
				}
				clean = append(clean, f)
			}
			st.FallbackOn = clean
		}
	}
	return nil
}

// ValidateGatewayURL checks scheme, absence of userinfo/query/fragment, and blocks link-local/metadata IPs.
func ValidateGatewayURL(raw string, allowPrivate bool) error {
	if raw == "" || len(raw) > 512 {
		return fmt.Errorf("base_url is required (at most 512 characters)")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("base_url must be a valid http(s) URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("base_url must not contain credentials, query parameters, or fragments")
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("base_url must be a scheme://host[:port] origin without a path")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if err := checkAllowedIP(ip, allowPrivate); err != nil {
			return err
		}
	}
	return nil
}

func checkAllowedIP(ip net.IP, allowPrivate bool) error {
	if ip == nil {
		return errors.New("invalid IP address")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	// Always block link-local / cloud metadata (169.254.0.0/16, fe80::/10), unspecified (0.0.0.0/8, ::), and multicast.
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("gateway address %s is not allowed (link-local/metadata/unspecified)", ip.String())
	}
	if len(ip) == 4 && ip[0] == 0 {
		return fmt.Errorf("gateway address %s is not allowed", ip.String())
	}
	if !allowPrivate && (ip.IsLoopback() || ip.IsPrivate()) {
		return fmt.Errorf("private/loopback gateway address %s is not allowed", ip.String())
	}
	return nil
}

// newSafeHTTPClient builds an HTTP client that blocks redirects and validates resolved IPs at dial time.
func newSafeHTTPClient(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}
			for _, ip := range ips {
				if err := checkAllowedIP(ip.IP, allowPrivate); err != nil {
					return nil, err
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func slugifyProfileID(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// ProfileStore persists AI profiles in MySQL (with AES-256-GCM sealed credentials via configstore.Key)
// and supports an in-memory fallback for tests or bootstrap-only deployments without DB/key.
type ProfileStore struct {
	db           *sql.DB
	key          *configstore.Key
	allowPrivate bool

	mu       sync.RWMutex
	mem      map[string]memProfile
	fallback *memProfile // in-memory boot fallback when DB is unavailable or empty
}

type memProfile struct {
	profile Profile
	creds   ProfileCredentials
}

// NewProfileStore constructs a ProfileStore. db and key may be nil (in-memory mode).
func NewProfileStore(db *sql.DB, key *configstore.Key, allowPrivate bool) *ProfileStore {
	return &ProfileStore{
		db:           db,
		key:          key,
		allowPrivate: allowPrivate,
		mem:          map[string]memProfile{},
	}
}

// StorageEnabled reports whether DB persistence and encryption key are both active.
func (s *ProfileStore) StorageEnabled() bool {
	return s != nil && s.db != nil && s.key != nil
}

// AllowPrivateURLs reports whether RFC1918/WireGuard/loopback gateway URLs are permitted.
func (s *ProfileStore) AllowPrivateURLs() bool {
	return s != nil && s.allowPrivate
}

// SetBootFallback installs an in-memory profile used only when the DB has no profiles (legacy env compat).
func (s *ProfileStore) SetBootFallback(p Profile, creds ProfileCredentials) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.IsDefault = true
	p.HasSecret = !creds.Empty()
	s.fallback = &memProfile{profile: p, creds: creds}
}

// List returns all profiles ordered with the default profile first, then by name. Never returns secrets.
func (s *ProfileStore) List(ctx context.Context) ([]Profile, error) {
	if s == nil {
		return nil, nil
	}
	if s.db == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		out := make([]Profile, 0, len(s.mem))
		for _, m := range s.mem {
			out = append(out, m.profile)
		}
		if len(out) == 0 && s.fallback != nil {
			out = append(out, s.fallback.profile)
		}
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, gateway_type, base_url, auth_type,
		       (auth_ciphertext IS NOT NULL AND OCTET_LENGTH(auth_ciphertext) > 0) AS has_secret,
		       default_tier, chain_json, is_default, updated_by, updated_by_name, updated_at
		FROM ai_profiles
		ORDER BY is_default DESC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Profile
	for rows.Next() {
		var p Profile
		var chainJSON string
		var isDef int
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Description, &p.GatewayType, &p.BaseURL, &p.AuthType,
			&p.HasSecret, &p.DefaultTier, &chainJSON, &isDef,
			&p.UpdatedBy, &p.UpdatedByName, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		p.IsDefault = isDef != 0
		_ = json.Unmarshal([]byte(chainJSON), &p.Chain)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		s.mu.RLock()
		fb := s.fallback
		s.mu.RUnlock()
		if fb != nil {
			out = append(out, fb.profile)
		}
	}
	return out, nil
}

// GetWithCredentials loads a profile and decrypts its credentials for server-side execution only.
func (s *ProfileStore) GetWithCredentials(ctx context.Context, id string) (Profile, ProfileCredentials, error) {
	if s == nil {
		return Profile{}, ProfileCredentials{}, ErrProfileNotFound
	}
	if s.db == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if id == "" {
			for _, m := range s.mem {
				if m.profile.IsDefault {
					return m.profile, m.creds, nil
				}
			}
			if s.fallback != nil {
				return s.fallback.profile, s.fallback.creds, nil
			}
			return Profile{}, ProfileCredentials{}, ErrProfileNotFound
		}
		if m, ok := s.mem[id]; ok {
			return m.profile, m.creds, nil
		}
		if s.fallback != nil && s.fallback.profile.ID == id {
			return s.fallback.profile, s.fallback.creds, nil
		}
		return Profile{}, ProfileCredentials{}, ErrProfileNotFound
	}

	var row *sql.Row
	if id == "" {
		row = s.db.QueryRowContext(ctx, `
			SELECT id, name, description, gateway_type, base_url, auth_type,
			       auth_nonce, auth_ciphertext, default_tier, chain_json, is_default,
			       updated_by, updated_by_name, updated_at
			FROM ai_profiles
			WHERE is_default = 1
			LIMIT 1`)
	} else {
		row = s.db.QueryRowContext(ctx, `
			SELECT id, name, description, gateway_type, base_url, auth_type,
			       auth_nonce, auth_ciphertext, default_tier, chain_json, is_default,
			       updated_by, updated_by_name, updated_at
			FROM ai_profiles
			WHERE id = ?
			LIMIT 1`, id)
	}
	var p Profile
	var nonce, ct []byte
	var chainJSON string
	var isDef int
	err := row.Scan(
		&p.ID, &p.Name, &p.Description, &p.GatewayType, &p.BaseURL, &p.AuthType,
		&nonce, &ct, &p.DefaultTier, &chainJSON, &isDef,
		&p.UpdatedBy, &p.UpdatedByName, &p.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		s.mu.RLock()
		fb := s.fallback
		s.mu.RUnlock()
		if fb != nil && (id == "" || fb.profile.ID == id) {
			return fb.profile, fb.creds, nil
		}
		return Profile{}, ProfileCredentials{}, ErrProfileNotFound
	}
	if err != nil {
		return Profile{}, ProfileCredentials{}, err
	}
	p.IsDefault = isDef != 0
	p.HasSecret = len(ct) > 0
	_ = json.Unmarshal([]byte(chainJSON), &p.Chain)

	var creds ProfileCredentials
	if len(ct) > 0 {
		if s.key == nil {
			return p, creds, configstore.ErrNoKey
		}
		plain, err := s.key.Open(profileScope, p.ID, nonce, ct)
		if err != nil {
			return p, creds, err
		}
		if err := json.Unmarshal(plain, &creds); err != nil {
			return p, creds, configstore.ErrUndecryptable
		}
	}
	return p, creds, nil
}

// Save creates or updates a profile. On edit, if BaseURL or AuthType changes, fresh credentials are
// required (preventing write-only secret exfiltration to a new host). Blank credentials on edit with
// unchanged BaseURL + AuthType preserve the existing sealed secret.
func (s *ProfileStore) Save(ctx context.Context, in ProfileInput, actorID, actorName string) (Profile, error) {
	if err := in.NormalizeAndValidate(s.allowPrivate); err != nil {
		return Profile{}, err
	}
	chainBytes, err := json.Marshal(in.Chain)
	if err != nil {
		return Profile{}, err
	}

	if s.db == nil {
		return s.saveMem(in, actorID, actorName)
	}
	if s.key == nil && in.AuthType != ProfileAuthNone && !in.Credentials.Empty() {
		return Profile{}, configstore.ErrNoKey
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer func() { _ = tx.Rollback() }()

	var prevBaseURL, prevAuthType string
	var prevNonce, prevCT []byte
	var prevKeyID string
	var prevDefault int
	exists := false
	err = tx.QueryRowContext(ctx, `
		SELECT base_url, auth_type, auth_nonce, auth_ciphertext, key_id, is_default
		FROM ai_profiles WHERE id = ? FOR UPDATE`, in.ID).Scan(
		&prevBaseURL, &prevAuthType, &prevNonce, &prevCT, &prevKeyID, &prevDefault,
	)
	if err == nil {
		exists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Profile{}, err
	}

	if !exists {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM ai_profiles`).Scan(&count); err != nil {
			return Profile{}, err
		}
		if count >= maxProfilesPerDeployment {
			return Profile{}, fmt.Errorf("at most %d AI profiles are allowed", maxProfilesPerDeployment)
		}
		if count == 0 {
			in.IsDefault = true
		}
	} else if prevDefault != 0 {
		// Editing the current default keeps it as default unless another profile is explicitly set default.
		in.IsDefault = true
	}

	var nonce, ct []byte
	var keyID string
	switch {
	case in.AuthType == ProfileAuthNone:
		nonce, ct, keyID = nil, nil, ""
	case !in.Credentials.Empty():
		if err := validateCredsForAuth(in.AuthType, in.Credentials); err != nil {
			return Profile{}, err
		}
		if s.key == nil {
			return Profile{}, configstore.ErrNoKey
		}
		plain, _ := json.Marshal(in.Credentials)
		nonce, ct, err = s.key.Seal(profileScope, in.ID, plain)
		if err != nil {
			return Profile{}, err
		}
		keyID = s.key.ID()
	case exists:
		// Critical security guard: never carry over a saved secret to a different URL or auth type.
		if !strings.EqualFold(strings.TrimRight(prevBaseURL, "/"), in.BaseURL) || prevAuthType != in.AuthType {
			return Profile{}, ErrSecretRequiredOnURL
		}
		nonce, ct, keyID = prevNonce, prevCT, prevKeyID
	default:
		return Profile{}, fmt.Errorf("credentials are required for auth_type %q", in.AuthType)
	}

	if in.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE ai_profiles SET is_default = 0 WHERE is_default = 1`); err != nil {
			return Profile{}, err
		}
	}
	isDefInt := 0
	if in.IsDefault {
		isDefInt = 1
	}

	now := time.Now().UTC()
	if exists {
		_, err = tx.ExecContext(ctx, `
			UPDATE ai_profiles
			SET name = ?, description = ?, gateway_type = ?, base_url = ?, auth_type = ?,
			    auth_nonce = ?, auth_ciphertext = ?, key_id = ?, default_tier = ?, chain_json = ?,
			    is_default = ?, updated_by = ?, updated_by_name = ?, updated_at = ?
			WHERE id = ?`,
			in.Name, in.Description, in.GatewayType, in.BaseURL, in.AuthType,
			nonce, ct, keyID, in.DefaultTier, string(chainBytes),
			isDefInt, actorID, actorName, now, in.ID,
		)
	} else {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO ai_profiles
			  (id, name, description, gateway_type, base_url, auth_type,
			   auth_nonce, auth_ciphertext, key_id, default_tier, chain_json,
			   is_default, updated_by, updated_by_name, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			in.ID, in.Name, in.Description, in.GatewayType, in.BaseURL, in.AuthType,
			nonce, ct, keyID, in.DefaultTier, string(chainBytes),
			isDefInt, actorID, actorName, now,
		)
	}
	if err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, err
	}
	return Profile{
		ID:            in.ID,
		Name:          in.Name,
		Description:   in.Description,
		GatewayType:   in.GatewayType,
		BaseURL:       in.BaseURL,
		AuthType:      in.AuthType,
		HasSecret:     len(ct) > 0,
		DefaultTier:   in.DefaultTier,
		Chain:         in.Chain,
		IsDefault:     in.IsDefault,
		UpdatedBy:     actorID,
		UpdatedByName: actorName,
		UpdatedAt:     now,
	}, nil
}

func (s *ProfileStore) saveMem(in ProfileInput, actorID, actorName string) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, exists := s.mem[in.ID]
	if !exists && len(s.mem) >= maxProfilesPerDeployment {
		return Profile{}, fmt.Errorf("at most %d AI profiles are allowed", maxProfilesPerDeployment)
	}
	if !exists && len(s.mem) == 0 {
		in.IsDefault = true
	} else if exists && prev.profile.IsDefault {
		in.IsDefault = true
	}
	var creds ProfileCredentials
	switch {
	case in.AuthType == ProfileAuthNone:
	case !in.Credentials.Empty():
		if err := validateCredsForAuth(in.AuthType, in.Credentials); err != nil {
			return Profile{}, err
		}
		creds = in.Credentials
	case exists:
		if !strings.EqualFold(prev.profile.BaseURL, in.BaseURL) || prev.profile.AuthType != in.AuthType {
			return Profile{}, ErrSecretRequiredOnURL
		}
		creds = prev.creds
	default:
		return Profile{}, fmt.Errorf("credentials are required for auth_type %q", in.AuthType)
	}
	if in.IsDefault {
		for k, v := range s.mem {
			v.profile.IsDefault = false
			s.mem[k] = v
		}
	}
	p := Profile{
		ID:            in.ID,
		Name:          in.Name,
		Description:   in.Description,
		GatewayType:   in.GatewayType,
		BaseURL:       in.BaseURL,
		AuthType:      in.AuthType,
		HasSecret:     !creds.Empty(),
		DefaultTier:   in.DefaultTier,
		Chain:         in.Chain,
		IsDefault:     in.IsDefault,
		UpdatedBy:     actorID,
		UpdatedByName: actorName,
		UpdatedAt:     time.Now().UTC(),
	}
	s.mem[in.ID] = memProfile{profile: p, creds: creds}
	return p, nil
}

func validateCredsForAuth(authType string, c ProfileCredentials) error {
	switch authType {
	case ProfileAuthBasic:
		if strings.TrimSpace(c.LoginID) == "" || strings.TrimSpace(c.SecretKey) == "" {
			return fmt.Errorf("basic auth requires both login_id and secret_key")
		}
	case ProfileAuthBearer:
		if strings.TrimSpace(c.BearerToken) == "" {
			return fmt.Errorf("bearer auth requires bearer_token")
		}
	}
	return nil
}

// SetDefault atomically marks id as the sole default profile.
func (s *ProfileStore) SetDefault(ctx context.Context, id, actorID, actorName string) error {
	if s.db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.mem[id]; !ok {
			return ErrProfileNotFound
		}
		now := time.Now().UTC()
		for k, v := range s.mem {
			v.profile.IsDefault = (k == id)
			if k == id {
				v.profile.UpdatedBy = actorID
				v.profile.UpdatedByName = actorName
				v.profile.UpdatedAt = now
			}
			s.mem[k] = v
		}
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var found string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM ai_profiles WHERE id = ? FOR UPDATE`, id).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProfileNotFound
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ai_profiles SET is_default = 0 WHERE is_default = 1`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE ai_profiles SET is_default = 1, updated_by = ?, updated_by_name = ?, updated_at = UTC_TIMESTAMP(3)
		WHERE id = ?`, actorID, actorName, id); err != nil {
		return err
	}
	return tx.Commit()
}

// Delete removes a non-default profile. Refuses to delete the active default.
func (s *ProfileStore) Delete(ctx context.Context, id string) error {
	if s.db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		m, ok := s.mem[id]
		if !ok {
			return ErrProfileNotFound
		}
		if m.profile.IsDefault {
			return ErrCannotDeleteDefault
		}
		delete(s.mem, id)
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var isDef int
	if err := tx.QueryRowContext(ctx, `SELECT is_default FROM ai_profiles WHERE id = ? FOR UPDATE`, id).Scan(&isDef); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProfileNotFound
		}
		return err
	}
	if isDef != 0 {
		return ErrCannotDeleteDefault
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ai_profiles WHERE id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SeedFromFile idempotently loads initial profiles from a JSON file when the store currently has 0
// persisted profiles. If baseURL / defaultCreds are provided, blank values in the seed entries
// inherit them so seed files do not need to duplicate secrets.
func (s *ProfileStore) SeedFromFile(ctx context.Context, path string, defaultBaseURL string, defaultCreds ProfileCredentials) (int, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, nil
	}
	existing, err := s.List(ctx)
	if err != nil {
		return 0, err
	}
	// If any non-fallback profile already exists, seeding is a no-op.
	if len(existing) > 0 {
		s.mu.RLock()
		isOnlyFallback := len(existing) == 1 && s.fallback != nil && existing[0].ID == s.fallback.profile.ID
		s.mu.RUnlock()
		if !isOnlyFallback {
			return 0, nil
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read AI profiles seed file %s: %w", path, err)
	}
	var seed struct {
		Profiles []ProfileInput `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &seed); err != nil {
		return 0, fmt.Errorf("parse AI profiles seed file %s: %w", path, err)
	}
	added := 0
	for _, in := range seed.Profiles {
		if strings.TrimSpace(in.BaseURL) == "" {
			in.BaseURL = defaultBaseURL
		}
		if in.AuthType == "" {
			in.AuthType = ProfileAuthBasic
		}
		if in.AuthType == ProfileAuthBasic && in.Credentials.Empty() && !defaultCreds.Empty() {
			in.Credentials = defaultCreds
		}
		if _, err := s.Save(ctx, in, "system", "boot-seed"); err != nil {
			return added, fmt.Errorf("seed profile %q: %w", in.Name, err)
		}
		added++
	}
	return added, nil
}

// EnvDefaultChain builds the env-default boot chain: the primary upstream (with model as its heavy
// model) followed by each comma-separated fallback provider, skipping blanks and duplicates.
func EnvDefaultChain(primary, model, fallbacks string) []FallbackStep {
	on := []string{FallbackQuota, FallbackUnavailable}
	chain := []FallbackStep{{Provider: primary, HeavyModel: model, FallbackOn: on}}
	seen := map[string]bool{primary: true}
	for _, p := range strings.Split(fallbacks, ",") {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		chain = append(chain, FallbackStep{Provider: p, FallbackOn: on})
	}
	return chain
}
