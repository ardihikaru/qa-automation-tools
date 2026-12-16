// Package evidence stores recorded Playwright .webm videos on local disk (no MinIO required),
// enforces max N latest videos per test case (default 3) and TTL auto-deletion (default 7 days),
// and signs short-lived HMAC-SHA256 URL tokens so videos cannot be opened without authorization.
package evidence

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultRetentionDays = 7
	DefaultMaxPerCase    = 3
	DefaultTokenTTL      = 60 * time.Minute
	MaxVideoBytes        = 100 * 1024 * 1024 // 100 MiB safety cap
)

var (
	ErrNotFound     = errors.New("evidence not found")
	ErrTooLarge     = errors.New("video exceeds maximum size")
	ErrInvalidToken = errors.New("invalid or expired evidence token")
	safeSegmentRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
)

// Config configures the local evidence store.
type Config struct {
	Dir           string
	RetentionDays int
	MaxPerCase    int
	TokenTTL      time.Duration
	SigningSecret []byte
}

// Record is one stored video evidence row.
type Record struct {
	ID          string    `json:"id"`
	ProductID   int       `json:"product_id"`
	CaseCode    string    `json:"case_code"`
	JobID       string    `json:"job_id"`
	WorkerName  string    `json:"worker_name"`
	FilePath    string    `json:"-"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	DurationMs  *int64    `json:"duration_ms,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	PlayURL     string    `json:"play_url,omitempty"`
	DownloadURL string    `json:"download_url,omitempty"`
}

// SaveInput carries metadata for a newly captured video.
type SaveInput struct {
	ProductID   int
	CaseCode    string
	JobID       string
	WorkerName  string
	ContentType string
	DurationMs  *int64
}

// Store manages local .webm files and their MySQL metadata.
type Store struct {
	db            *sql.DB
	dir           string
	retentionDays int
	maxPerCase    int
	tokenTTL      time.Duration
	secret        []byte
}

// New constructs a Store. If dir is empty, returns nil (evidence storage disabled).
func New(db *sql.DB, cfg Config) (*Store, error) {
	dir := strings.TrimSpace(cfg.Dir)
	if dir == "" {
		return nil, nil
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return nil, fmt.Errorf("evidence dir: %w", err)
	}
	ret := cfg.RetentionDays
	if ret <= 0 {
		ret = DefaultRetentionDays
	}
	maxKeep := cfg.MaxPerCase
	if maxKeep <= 0 {
		maxKeep = DefaultMaxPerCase
	}
	ttl := cfg.TokenTTL
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	sec := cfg.SigningSecret
	if len(sec) == 0 {
		// Ephemeral per-process fallback if no key configured.
		sec = make([]byte, 32)
		_, _ = rand.Read(sec)
	}
	return &Store{
		db:            db,
		dir:           absDir,
		retentionDays: ret,
		maxPerCase:    maxKeep,
		tokenTTL:      ttl,
		secret:        sec,
	}, nil
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "ev-" + hex.EncodeToString(b[:])
}

// SignToken creates an HMAC-SHA256 token "<exp_unix>.<hex_sig>" valid until now + tokenTTL.
func (s *Store) SignToken(id string, now time.Time) string {
	exp := now.UTC().Add(s.tokenTTL).Unix()
	mac := hmac.New(sha256.New, s.secret)
	_, _ = fmt.Fprintf(mac, "%s:%d", id, exp)
	return fmt.Sprintf("%d.%s", exp, hex.EncodeToString(mac.Sum(nil)))
}

// VerifyToken checks signature (constant-time) and expiry for the given evidence ID.
func (s *Store) VerifyToken(id, token string, now time.Time) bool {
	if s == nil || id == "" || token == "" {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return false
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || now.UTC().Unix() > exp {
		return false
	}
	got, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.secret)
	_, _ = fmt.Fprintf(mac, "%s:%d", id, exp)
	return hmac.Equal(got, mac.Sum(nil))
}

// WithURLs populates freshly signed PlayURL and DownloadURL on a Record.
func (s *Store) WithURLs(r Record, now time.Time) Record {
	tok := s.SignToken(r.ID, now)
	r.PlayURL = fmt.Sprintf("/api/evidence/videos/%s?token=%s", r.ID, tok)
	r.DownloadURL = fmt.Sprintf("/api/evidence/videos/%s?token=%s&download=1", r.ID, tok)
	return r
}

func (s *Store) absPath(rel string) (string, error) {
	cleaned := filepath.Clean(rel)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", errors.New("invalid evidence path")
	}
	full := filepath.Join(s.dir, cleaned)
	if !strings.HasPrefix(full, s.dir+string(filepath.Separator)) {
		return "", errors.New("evidence path escapes store dir")
	}
	return full, nil
}

// Save streams r to disk, records metadata in MySQL, and prunes older videos beyond maxPerCase.
func (s *Store) Save(ctx context.Context, in SaveInput, r io.Reader) (*Record, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("evidence store unavailable")
	}
	if !safeSegmentRe.MatchString(in.CaseCode) {
		return nil, fmt.Errorf("invalid case_code %q", in.CaseCode)
	}
	ct := strings.TrimSpace(in.ContentType)
	if ct == "" {
		ct = "video/webm"
	}
	id := newID()
	rel := filepath.Join(strconv.Itoa(in.ProductID), in.CaseCode, id+".webm")
	full, err := s.absPath(rel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return nil, err
	}
	tmp := full + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return nil, err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, MaxVideoBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return nil, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return nil, closeErr
	}
	if n == 0 {
		_ = os.Remove(tmp)
		return nil, errors.New("empty video stream")
	}
	if n > MaxVideoBytes {
		_ = os.Remove(tmp)
		return nil, ErrTooLarge
	}
	if err := os.Rename(tmp, full); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}

	now := time.Now().UTC()
	exp := now.Add(time.Duration(s.retentionDays) * 24 * time.Hour)
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO case_run_evidences
			(id, product_id, case_code, job_id, worker_name, file_path, content_type, size_bytes, duration_ms, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, in.ProductID, in.CaseCode, in.JobID, in.WorkerName, filepath.ToSlash(rel), ct, n, in.DurationMs, now, exp)
	if err != nil {
		_ = os.Remove(full)
		return nil, err
	}

	// Prune oldest videos beyond maxPerCase (default 3) for this (product_id, case_code).
	_, _ = s.PruneCase(ctx, in.ProductID, in.CaseCode)

	rec := s.WithURLs(Record{
		ID: id, ProductID: in.ProductID, CaseCode: in.CaseCode, JobID: in.JobID,
		WorkerName: in.WorkerName, FilePath: filepath.ToSlash(rel), ContentType: ct,
		SizeBytes: n, DurationMs: in.DurationMs, CreatedAt: now, ExpiresAt: exp,
	}, now)
	return &rec, nil
}

// PruneCase deletes any videos beyond maxPerCase for (productID, caseCode), keeping the latest.
func (s *Store) PruneCase(ctx context.Context, productID int, caseCode string) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, file_path FROM case_run_evidences
		WHERE product_id = ? AND case_code = ?
		ORDER BY created_at DESC, id DESC`, productID, caseCode)
	if err != nil {
		return 0, err
	}
	type item struct{ id, path string }
	var all []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.path); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, it)
	}
	rows.Close()
	if len(all) <= s.maxPerCase {
		return 0, nil
	}
	deleted := 0
	for _, old := range all[s.maxPerCase:] {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM case_run_evidences WHERE id = ?`, old.id); err == nil {
			if full, err := s.absPath(filepath.FromSlash(old.path)); err == nil {
				_ = os.Remove(full)
			}
			deleted++
		}
	}
	return deleted, nil
}

// SweepExpired removes all expired videos (> 7 days) from MySQL and local disk.
func (s *Store) SweepExpired(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	now := time.Now().UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT id, file_path FROM case_run_evidences WHERE expires_at <= ?`, now)
	if err != nil {
		if strings.Contains(err.Error(), "doesn't exist") || strings.Contains(err.Error(), "1146") {
			return 0, nil
		}
		return 0, err
	}
	type item struct{ id, path string }
	var expired []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.path); err != nil {
			rows.Close()
			return 0, err
		}
		expired = append(expired, it)
	}
	rows.Close()
	deleted := 0
	for _, it := range expired {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM case_run_evidences WHERE id = ?`, it.id); err == nil {
			if full, err := s.absPath(filepath.FromSlash(it.path)); err == nil {
				_ = os.Remove(full)
			}
			deleted++
		}
	}
	return deleted, nil
}

// ListByCase returns up to maxPerCase latest unexpired videos for a test case with signed URLs.
func (s *Store) ListByCase(ctx context.Context, productID int, caseCode string) ([]Record, error) {
	if s == nil || s.db == nil {
		return []Record{}, nil
	}
	now := time.Now().UTC()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, product_id, case_code, job_id, worker_name, file_path, content_type, size_bytes, duration_ms, created_at, expires_at
		FROM case_run_evidences
		WHERE product_id = ? AND case_code = ? AND expires_at > ?
		ORDER BY created_at DESC, id DESC
		LIMIT ?`, productID, caseCode, now, s.maxPerCase)
	if err != nil {
		if strings.Contains(err.Error(), "doesn't exist") || strings.Contains(err.Error(), "1146") {
			return []Record{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := make([]Record, 0, s.maxPerCase)
	for rows.Next() {
		var r Record
		var dur sql.NullInt64
		if err := rows.Scan(&r.ID, &r.ProductID, &r.CaseCode, &r.JobID, &r.WorkerName, &r.FilePath, &r.ContentType, &r.SizeBytes, &dur, &r.CreatedAt, &r.ExpiresAt); err != nil {
			return nil, err
		}
		if dur.Valid {
			v := dur.Int64
			r.DurationMs = &v
		}
		out = append(out, s.WithURLs(r, now))
	}
	return out, rows.Err()
}

// GetByJob returns the evidence record for a single job, if any.
func (s *Store) GetByJob(ctx context.Context, jobID string) (*Record, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	var r Record
	var dur sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, product_id, case_code, job_id, worker_name, file_path, content_type, size_bytes, duration_ms, created_at, expires_at
		FROM case_run_evidences
		WHERE job_id = ? AND expires_at > ?
		ORDER BY created_at DESC LIMIT 1`, jobID, now).Scan(
		&r.ID, &r.ProductID, &r.CaseCode, &r.JobID, &r.WorkerName, &r.FilePath, &r.ContentType, &r.SizeBytes, &dur, &r.CreatedAt, &r.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		if strings.Contains(err.Error(), "doesn't exist") || strings.Contains(err.Error(), "1146") {
			return nil, nil
		}
		return nil, err
	}
	if dur.Valid {
		v := dur.Int64
		r.DurationMs = &v
	}
	rec := s.WithURLs(r, now)
	return &rec, nil
}

// Get returns the metadata and absolute disk path for one unexpired evidence ID.
func (s *Store) Get(ctx context.Context, id string) (*Record, string, error) {
	if s == nil || s.db == nil {
		return nil, "", ErrNotFound
	}
	var r Record
	var dur sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, product_id, case_code, job_id, worker_name, file_path, content_type, size_bytes, duration_ms, created_at, expires_at
		FROM case_run_evidences
		WHERE id = ? AND expires_at > ?`, id, time.Now().UTC()).Scan(
		&r.ID, &r.ProductID, &r.CaseCode, &r.JobID, &r.WorkerName, &r.FilePath, &r.ContentType, &r.SizeBytes, &dur, &r.CreatedAt, &r.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", ErrNotFound
	}
	if err != nil {
		return nil, "", err
	}
	if dur.Valid {
		v := dur.Int64
		r.DurationMs = &v
	}
	full, err := s.absPath(filepath.FromSlash(r.FilePath))
	if err != nil {
		return nil, "", err
	}
	if _, err := os.Stat(full); err != nil {
		return nil, "", ErrNotFound
	}
	return &r, full, nil
}
