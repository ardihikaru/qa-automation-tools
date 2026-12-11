package configstore

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/db"
)

var (
	// ErrDisabled means no key is loaded: nothing can be stored or opened.
	ErrDisabled = errors.New("configuration storage is disabled")
	// ErrNotFound means no row exists for (scope, key).
	ErrNotFound = errors.New("not stored")
	// ErrKeyMismatch means the row was sealed under another QATOOL_CONFIG_KEY.
	ErrKeyMismatch = errors.New("sealed with another QATOOL_CONFIG_KEY")
)

// Audit actions (config_audit.action).
const (
	ActionSet     = "set"
	ActionClear   = "clear"
	ActionRestart = "restart"
	ActionImport  = "import"
)

// Actor is who changes a value (the real user, never an impersonated identity).
type Actor struct {
	ID   string
	Name string
	IP   string
}

// Meta describes a stored row without its value.
type Meta struct {
	Key       string
	KeyID     string
	UpdatedBy string
	UpdatedAt time.Time
	// Version changes on every write (hex of the nonce).
	Version string
}

// AuditEntry is one config_audit row. It never holds a value.
type AuditEntry struct {
	ID        int64     `json:"id"`
	At        time.Time `json:"at"`
	ActorID   string    `json:"-"`
	ActorName string    `json:"actor_name"`
	Scope     string    `json:"scope"`
	Key       string    `json:"k"`
	Action    string    `json:"action"`
	IP        string    `json:"ip"`
}

// Store reads and writes sealed values. Key nil = storage disabled.
type Store struct {
	DB  *db.DB
	Key *Key
}

// Enabled reports whether values can be stored and opened.
func (s *Store) Enabled() bool { return s != nil && s.DB != nil && s.Key != nil }

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Put seals and upserts a value and writes its audit row in one transaction.
func (s *Store) Put(ctx context.Context, scope, key, value string, actor Actor, action, auditKey string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	nonce, ct, err := s.Key.Seal(scope, key, []byte(value))
	if err != nil {
		return err
	}
	return s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO config_values (scope, k, nonce, ciphertext, key_id, updated_by, updated_by_name, updated_at)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(3))
ON DUPLICATE KEY UPDATE nonce = VALUES(nonce), ciphertext = VALUES(ciphertext), key_id = VALUES(key_id),
  updated_by = VALUES(updated_by), updated_by_name = VALUES(updated_by_name), updated_at = VALUES(updated_at)`,
			scope, key, nonce, ct, s.Key.ID(), nullIfEmpty(actor.ID), clip(actor.Name, 100)); err != nil {
			return err
		}
		return insertAudit(ctx, tx, actor, scope, auditKey, action)
	})
}

// ErrStale is returned by PutIfVersion and DeleteIfVersion when the row changed (or appeared, or
// disappeared) since the caller read version.
var ErrStale = errors.New("configstore: the value changed since it was read")

// PutIfVersion is Put guarded by optimistic concurrency: version is the Meta.Version the caller
// read, or "" when the caller saw no row (then the row must still not exist). A mismatch is ErrStale
// and nothing is written.
func (s *Store) PutIfVersion(ctx context.Context, scope, key, value, version string, actor Actor, action, auditKey string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	nonce, ct, err := s.Key.Seal(scope, key, []byte(value))
	if err != nil {
		return err
	}
	var want []byte
	if version != "" {
		if want, err = hex.DecodeString(version); err != nil {
			return ErrStale
		}
	}
	return s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		var res sql.Result
		var err error
		if want == nil {
			res, err = tx.ExecContext(ctx, `INSERT IGNORE INTO config_values (scope, k, nonce, ciphertext, key_id, updated_by, updated_by_name, updated_at)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(3))`, scope, key, nonce, ct, s.Key.ID(), nullIfEmpty(actor.ID), clip(actor.Name, 100))
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE config_values SET nonce = ?, ciphertext = ?, key_id = ?, updated_by = ?, updated_by_name = ?, updated_at = UTC_TIMESTAMP(3)
WHERE scope = ? AND k = ? AND nonce = ?`, nonce, ct, s.Key.ID(), nullIfEmpty(actor.ID), clip(actor.Name, 100), scope, key, want)
		}
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrStale
		}
		return insertAudit(ctx, tx, actor, scope, auditKey, action)
	})
}

// DeleteIfVersion deletes the row only while it still has version; otherwise ErrStale.
func (s *Store) DeleteIfVersion(ctx context.Context, scope, key, version string, actor Actor, auditKey string) error {
	if !s.Enabled() {
		return ErrDisabled
	}
	want, err := hex.DecodeString(version)
	if err != nil || len(want) == 0 {
		return ErrStale
	}
	return s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM config_values WHERE scope = ? AND k = ? AND nonce = ?`, scope, key, want)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrStale
		}
		return insertAudit(ctx, tx, actor, scope, auditKey, ActionClear)
	})
}

// Delete removes a row; it reports whether one existed and audits only then.
func (s *Store) Delete(ctx context.Context, scope, key string, actor Actor, auditKey string) (bool, error) {
	if !s.Enabled() {
		return false, ErrDisabled
	}
	deleted := false
	err := s.DB.WithTx(ctx, func(tx *sql.Tx) error {
		deleted = false
		res, err := tx.ExecContext(ctx, `DELETE FROM config_values WHERE scope = ? AND k = ?`, scope, key)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		deleted = true
		return insertAudit(ctx, tx, actor, scope, auditKey, ActionClear)
	})
	return deleted, err
}

// Get opens a stored value.
func (s *Store) Get(ctx context.Context, scope, key string) (string, error) {
	if s == nil || s.DB == nil {
		return "", ErrDisabled
	}
	var nonce, ct []byte
	var keyID string
	err := s.DB.QueryRow(ctx, `SELECT nonce, ciphertext, key_id FROM config_values WHERE scope = ? AND k = ?`, scope, key).Scan(&nonce, &ct, &keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if s.Key == nil {
		return "", ErrDisabled
	}
	if keyID != s.Key.ID() {
		return "", ErrKeyMismatch
	}
	out, err := s.Key.Open(scope, key, nonce, ct)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// Row is a sealed row as read for the boot overlay.
type Row struct {
	Key        string
	KeyID      string
	Nonce      []byte
	Ciphertext []byte
	Version    string
}

// Rows reads every sealed row of a scope (for the boot overlay; never leaves the process).
func (s *Store) Rows(ctx context.Context, scope string) ([]Row, error) {
	if s == nil || s.DB == nil {
		return nil, ErrDisabled
	}
	rows, err := s.DB.Query(ctx, `SELECT k, key_id, nonce, ciphertext FROM config_values WHERE scope = ? ORDER BY k`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.Key, &r.KeyID, &r.Nonce, &r.Ciphertext); err != nil {
			return nil, err
		}
		r.Version = hex.EncodeToString(r.Nonce)
		out = append(out, r)
	}
	return out, rows.Err()
}

// List returns metadata of every row of a scope. Never a value.
func (s *Store) List(ctx context.Context, scope string) ([]Meta, error) {
	if s == nil || s.DB == nil {
		return nil, ErrDisabled
	}
	rows, err := s.DB.Query(ctx, `SELECT k, key_id, updated_by_name, updated_at, nonce FROM config_values WHERE scope = ? ORDER BY k`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Meta{}
	for rows.Next() {
		var m Meta
		var nonce []byte
		if err := rows.Scan(&m.Key, &m.KeyID, &m.UpdatedBy, &m.UpdatedAt, &nonce); err != nil {
			return nil, err
		}
		m.Version = hex.EncodeToString(nonce)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Audit returns the newest audit rows of a scope ("" = all scopes), at most limit.
func (s *Store) Audit(ctx context.Context, scope string, limit int) ([]AuditEntry, error) {
	if s == nil || s.DB == nil {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	q := `SELECT id, at, actor_id, actor_name, scope, k, action, ip FROM config_audit`
	args := []interface{}{}
	if scope != "" {
		q += ` WHERE scope = ?`
		args = append(args, scope)
	}
	rows, err := s.DB.Query(ctx, q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.At, &e.ActorID, &e.ActorName, &e.Scope, &e.Key, &e.Action, &e.IP); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecordRestart writes the audit row of a restart.
func (s *Store) RecordRestart(ctx context.Context, actor Actor) error {
	if s == nil || s.DB == nil {
		return ErrDisabled
	}
	_, err := s.DB.Exec(ctx, `INSERT INTO config_audit (actor_id, actor_name, scope, k, action, ip) VALUES (?,?,?,?,?,?)`,
		clip(actor.ID, 64), clip(actor.Name, 100), ScopeServer, "", ActionRestart, clip(actor.IP, 64))
	return err
}

func insertAudit(ctx context.Context, tx *sql.Tx, actor Actor, scope, key, action string) error {
	switch action {
	case ActionSet, ActionClear, ActionRestart, ActionImport:
	default:
		return fmt.Errorf("configstore: unknown audit action %q", action)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO config_audit (actor_id, actor_name, scope, k, action, ip) VALUES (?,?,?,?,?,?)`,
		clip(actor.ID, 64), clip(actor.Name, 100), scope, clip(key, 80), action, clip(actor.IP, 64))
	return err
}

// JoinNames is the audit key of a change to several names (comma-joined, clipped to 80).
func JoinNames(names []string) string {
	s := strings.Join(names, ",")
	if len(s) > 80 {
		s = s[:77] + "..."
	}
	return s
}

func nullIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return clip(s, 64)
}

// ProductScope is the scope of a product's runner env.
func ProductScope(id int) string { return fmt.Sprintf("product:%d", id) }
