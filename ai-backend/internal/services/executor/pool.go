package executor

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/configstore"
)

const (
	workerScope        = "executor_worker"
	EnvDefaultWorkerID = "env-default"
)

var (
	ErrWorkerNotFound   = errors.New("executor worker not found")
	ErrNoHealthyWorker  = errors.New("no healthy playwright-executor worker available")
	ErrNoLocalWorker    = errors.New("no local playwright-executor worker configured")
	workerNameRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,119}$`)
	sshHostRe           = regexp.MustCompile(`^[A-Za-z0-9._:@ -]{0,120}$`)
)

// Worker is one registered playwright-executor instance (local or remote VM).
type Worker struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	SSHHost        string    `json:"ssh_host"`
	URL            string    `json:"url"`
	HasToken       bool      `json:"has_token"`
	IsLocal        bool      `json:"is_local"`
	MaxConcurrency int       `json:"max_concurrency"`
	MaxQueue       int       `json:"max_queue"`
	Enabled        bool      `json:"enabled"`
	Notes          string    `json:"notes"`
	Source         string    `json:"source"` // "db" | "env"
	CreatedAt      time.Time `json:"created_at,omitempty"`
	UpdatedAt      time.Time `json:"updated_at,omitempty"`
}

// WorkerInput is used to create or update a worker.
type WorkerInput struct {
	Name           string `json:"name"`
	SSHHost        string `json:"ssh_host"`
	URL            string `json:"url"`
	Token          string `json:"token,omitempty"`
	IsLocal        bool   `json:"is_local"`
	MaxConcurrency int    `json:"max_concurrency"`
	MaxQueue       int    `json:"max_queue"`
	Enabled        bool   `json:"enabled"`
	Notes          string `json:"notes"`
}

// WorkerStatus combines persisted Worker config with live health & queue info.
type WorkerStatus struct {
	Worker
	Status         string            `json:"status"` // ok | degraded | unreachable | disabled
	Chromium       string            `json:"chromium,omitempty"`
	ActiveCount    int               `json:"active_count"`
	QueuedCount    int               `json:"queued_count"`
	Active         []QueueJobSummary `json:"active"`
	Queued         []QueueJobSummary `json:"queued"`
	Memory         MemoryStats       `json:"memory,omitempty"`
	RSSMB          int               `json:"rss_mb,omitempty"`
	HealthError    string            `json:"health_error,omitempty"`
	CheckedAt      time.Time         `json:"checked_at"`
}

// PickedWorker is returned by Pool.Pick when dispatching a job.
type PickedWorker struct {
	ID      string
	Name    string
	IsLocal bool
	Client  *Client
}

// WorkerStore persists workers in MySQL with AES-256-GCM sealed bearer tokens.
type WorkerStore struct {
	db  *sql.DB
	key *configstore.Key
}

func NewWorkerStore(db *sql.DB, key *configstore.Key) *WorkerStore {
	return &WorkerStore{db: db, key: key}
}

func validateWorkerInput(in WorkerInput, requireToken bool) error {
	in.Name = strings.TrimSpace(in.Name)
	if !workerNameRe.MatchString(in.Name) {
		return fmt.Errorf("name must be 1..120 letters, digits, spaces, '.', '_' or '-'")
	}
	if !sshHostRe.MatchString(strings.TrimSpace(in.SSHHost)) {
		return fmt.Errorf("ssh_host contains invalid characters")
	}
	u, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url must be a valid http(s) URL")
	}
	if requireToken && len(strings.TrimSpace(in.Token)) < 16 {
		return fmt.Errorf("token must be at least 16 characters")
	}
	if in.MaxConcurrency < 1 || in.MaxConcurrency > 16 {
		return fmt.Errorf("max_concurrency must be between 1 and 16")
	}
	if in.MaxQueue < 0 || in.MaxQueue > 100 {
		return fmt.Errorf("max_queue must be between 0 and 100")
	}
	if len(in.Notes) > 500 {
		return fmt.Errorf("notes must be at most 500 characters")
	}
	return nil
}

func newWorkerID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "wrk-" + hex.EncodeToString(b[:])
}

type workerRow struct {
	Worker
	token string
}

func (s *WorkerStore) listRows(ctx context.Context) ([]workerRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, ssh_host, url, token_nonce, token_ciphertext, key_id,
		       is_local, max_concurrency, max_queue, enabled, notes, created_at, updated_at
		FROM executor_workers
		ORDER BY is_local DESC, name ASC`)
	if err != nil {
		// Table may not exist yet before migrations run.
		if strings.Contains(err.Error(), "doesn't exist") || strings.Contains(err.Error(), "1146") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []workerRow
	for rows.Next() {
		var r workerRow
		var nonce, ct []byte
		var keyID string
		if err := rows.Scan(&r.ID, &r.Name, &r.SSHHost, &r.URL, &nonce, &ct, &keyID,
			&r.IsLocal, &r.MaxConcurrency, &r.MaxQueue, &r.Enabled, &r.Notes, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Source = "db"
		r.HasToken = len(ct) > 0
		if len(ct) > 0 && s.key != nil {
			if pt, err := s.key.Open(workerScope, r.ID, nonce, ct); err == nil {
				r.token = string(pt)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *WorkerStore) Create(ctx context.Context, in WorkerInput) (Worker, error) {
	if s == nil || s.db == nil {
		return Worker{}, errors.New("database unavailable")
	}
	if err := validateWorkerInput(in, true); err != nil {
		return Worker{}, err
	}
	if s.key == nil {
		return Worker{}, configstore.ErrNoKey
	}
	id := newWorkerID()
	nonce, ct, err := s.key.Seal(workerScope, id, []byte(strings.TrimSpace(in.Token)))
	if err != nil {
		return Worker{}, err
	}
	now := time.Now().UTC()
	u := strings.TrimRight(strings.TrimSpace(in.URL), "/")
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO executor_workers
			(id, name, ssh_host, url, token_nonce, token_ciphertext, key_id, is_local, max_concurrency, max_queue, enabled, notes, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, strings.TrimSpace(in.Name), strings.TrimSpace(in.SSHHost), u,
		nonce, ct, s.key.ID(), in.IsLocal, in.MaxConcurrency, in.MaxQueue, in.Enabled, strings.TrimSpace(in.Notes), now, now)
	if err != nil {
		return Worker{}, err
	}
	return Worker{
		ID: id, Name: strings.TrimSpace(in.Name), SSHHost: strings.TrimSpace(in.SSHHost), URL: u,
		HasToken: true, IsLocal: in.IsLocal, MaxConcurrency: in.MaxConcurrency, MaxQueue: in.MaxQueue,
		Enabled: in.Enabled, Notes: strings.TrimSpace(in.Notes), Source: "db", CreatedAt: now, UpdatedAt: now,
	}, nil
}

func (s *WorkerStore) Update(ctx context.Context, id string, in WorkerInput) (Worker, error) {
	if s == nil || s.db == nil {
		return Worker{}, errors.New("database unavailable")
	}
	if err := validateWorkerInput(in, false); err != nil {
		return Worker{}, err
	}
	now := time.Now().UTC()
	u := strings.TrimRight(strings.TrimSpace(in.URL), "/")
	tok := strings.TrimSpace(in.Token)
	var res sql.Result
	var err error
	if tok != "" {
		if len(tok) < 16 {
			return Worker{}, fmt.Errorf("token must be at least 16 characters")
		}
		if s.key == nil {
			return Worker{}, configstore.ErrNoKey
		}
		nonce, ct, sealErr := s.key.Seal(workerScope, id, []byte(tok))
		if sealErr != nil {
			return Worker{}, sealErr
		}
		res, err = s.db.ExecContext(ctx, `
			UPDATE executor_workers
			SET name=?, ssh_host=?, url=?, token_nonce=?, token_ciphertext=?, key_id=?,
			    is_local=?, max_concurrency=?, max_queue=?, enabled=?, notes=?, updated_at=?
			WHERE id=?`,
			strings.TrimSpace(in.Name), strings.TrimSpace(in.SSHHost), u,
			nonce, ct, s.key.ID(), in.IsLocal, in.MaxConcurrency, in.MaxQueue, in.Enabled, strings.TrimSpace(in.Notes), now, id)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE executor_workers
			SET name=?, ssh_host=?, url=?, is_local=?, max_concurrency=?, max_queue=?, enabled=?, notes=?, updated_at=?
			WHERE id=?`,
			strings.TrimSpace(in.Name), strings.TrimSpace(in.SSHHost), u,
			in.IsLocal, in.MaxConcurrency, in.MaxQueue, in.Enabled, strings.TrimSpace(in.Notes), now, id)
	}
	if err != nil {
		return Worker{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Worker{}, ErrWorkerNotFound
	}
	rows, err := s.listRows(ctx)
	if err != nil {
		return Worker{}, err
	}
	for _, r := range rows {
		if r.ID == id {
			return r.Worker, nil
		}
	}
	return Worker{}, ErrWorkerNotFound
}

func (s *WorkerStore) Delete(ctx context.Context, id string) error {
	if s == nil || s.db == nil {
		return errors.New("database unavailable")
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM executor_workers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrWorkerNotFound
	}
	return nil
}

// Pool dispatches runs across configured workers (with fallback to PLAYWRIGHT_EXECUTOR_URL env).
type Pool struct {
	store       *WorkerStore
	fallback    *Client
	fallbackURL string

	mu      sync.Mutex
	clients map[string]*Client // keyed by workerID + "|" + url + "|" + token
}

func NewPool(store *WorkerStore, fallback *Client, fallbackURL string) *Pool {
	return &Pool{
		store:       store,
		fallback:    fallback,
		fallbackURL: strings.TrimRight(strings.TrimSpace(fallbackURL), "/"),
		clients:     make(map[string]*Client),
	}
}

func (p *Pool) Store() *WorkerStore { return p.store }

func (p *Pool) clientForRow(r workerRow) *Client {
	if r.Source == "env" && p.fallback != nil {
		return p.fallback
	}
	key := r.ID + "|" + r.URL + "|" + r.token
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[key]; ok {
		return c
	}
	c := New(Config{URL: r.URL, Token: r.token})
	if c != nil {
		p.clients[key] = c
	}
	return c
}

func (p *Pool) effectiveRows(ctx context.Context) ([]workerRow, error) {
	rows, err := p.store.listRows(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		return rows, nil
	}
	if p.fallback != nil && p.fallbackURL != "" {
		return []workerRow{{
			Worker: Worker{
				ID:             EnvDefaultWorkerID,
				Name:           "local-default",
				SSHHost:        "",
				URL:            p.fallbackURL,
				HasToken:       true,
				IsLocal:        true,
				MaxConcurrency: 1,
				MaxQueue:       10,
				Enabled:        true,
				Notes:          "Configured from PLAYWRIGHT_EXECUTOR_URL environment variable",
				Source:         "env",
			},
		}}, nil
	}
	return nil, nil
}

// ClientFor returns the Client for a specific worker ID (used when streaming reports/videos).
func (p *Pool) ClientFor(ctx context.Context, workerID string) (*Client, error) {
	if p == nil {
		return nil, ErrWorkerNotFound
	}
	if workerID == "" || workerID == EnvDefaultWorkerID {
		if p.fallback != nil {
			return p.fallback, nil
		}
	}
	rows, err := p.effectiveRows(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == workerID {
			c := p.clientForRow(r)
			if c != nil {
				return c, nil
			}
		}
	}
	if p.fallback != nil {
		return p.fallback, nil
	}
	return nil, ErrWorkerNotFound
}

func (p *Pool) probeRow(ctx context.Context, r workerRow) WorkerStatus {
	st := WorkerStatus{
		Worker:    r.Worker,
		Active:    []QueueJobSummary{},
		Queued:    []QueueJobSummary{},
		CheckedAt: time.Now().UTC(),
	}
	if !r.Enabled {
		st.Status = "disabled"
		return st
	}
	c := p.clientForRow(r)
	if c == nil {
		st.Status = "unreachable"
		st.HealthError = "missing URL or token"
		return st
	}
	pctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	h, err := c.HealthDetail(pctx)
	if err != nil {
		st.Status = "unreachable"
		st.HealthError = err.Error()
		return st
	}
	st.Status = h.Status
	st.Chromium = h.Chromium
	st.ActiveCount = h.ActiveCount
	if st.ActiveCount == 0 && h.Busy {
		st.ActiveCount = 1
	}
	st.QueuedCount = h.Queued
	st.Memory = h.Memory
	st.RSSMB = h.RSSMB
	if h.MaxConcurrency > 0 {
		st.MaxConcurrency = h.MaxConcurrency
	}
	if h.MaxQueue > 0 {
		st.MaxQueue = h.MaxQueue
	}
	if q, qerr := c.Queue(pctx); qerr == nil && q != nil {
		st.Active = q.Active
		st.Queued = q.Queued
		st.ActiveCount = len(q.Active)
		st.QueuedCount = len(q.Queued)
		if q.MaxConcurrency > 0 {
			st.MaxConcurrency = q.MaxConcurrency
		}
		if q.MaxQueue > 0 {
			st.MaxQueue = q.MaxQueue
		}
	}
	return st
}

// Statuses probes every configured worker concurrently and returns their live status and queues.
func (p *Pool) Statuses(ctx context.Context) ([]WorkerStatus, error) {
	if p == nil {
		return []WorkerStatus{}, nil
	}
	rows, err := p.effectiveRows(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]WorkerStatus, len(rows))
	var wg sync.WaitGroup
	for i, r := range rows {
		wg.Add(1)
		go func(idx int, row workerRow) {
			defer wg.Done()
			out[idx] = p.probeRow(ctx, row)
		}(i, r)
	}
	wg.Wait()
	return out, nil
}

// TestWorker probes a single worker by ID.
func (p *Pool) TestWorker(ctx context.Context, id string) (*WorkerStatus, error) {
	rows, err := p.effectiveRows(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.ID == id {
			st := p.probeRow(ctx, r)
			return &st, nil
		}
	}
	return nil, ErrWorkerNotFound
}

// SmokeTestWorker runs a real randomized headless Chromium script on a specific worker.
func (p *Pool) SmokeTestWorker(ctx context.Context, id string) (string, *SmokeTestResult, error) {
	rows, err := p.effectiveRows(ctx)
	if err != nil {
		return "", nil, err
	}
	for _, r := range rows {
		if r.ID == id {
			c := p.clientForRow(r)
			if c == nil {
				return r.Name, nil, errors.New("worker has missing URL or token")
			}
			res, err := c.SmokeTest(ctx)
			return r.Name, res, err
		}
	}
	return "", nil, ErrWorkerNotFound
}

// Pick selects the best worker for a job. When requireLocal is true (case_create/case_check),
// only local workers are eligible. Otherwise picks the least-loaded healthy worker.
func (p *Pool) Pick(ctx context.Context, requireLocal bool) (*PickedWorker, error) {
	if p == nil {
		return nil, ErrNoHealthyWorker
	}
	rows, err := p.effectiveRows(ctx)
	if err != nil {
		return nil, err
	}
	var candidates []workerRow
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		if requireLocal && !r.IsLocal {
			continue
		}
		candidates = append(candidates, r)
	}
	if len(candidates) == 0 {
		if requireLocal {
			return nil, ErrNoLocalWorker
		}
		return nil, ErrNoHealthyWorker
	}
	if len(candidates) == 1 {
		r := candidates[0]
		c := p.clientForRow(r)
		if c == nil {
			return nil, ErrNoHealthyWorker
		}
		return &PickedWorker{ID: r.ID, Name: r.Name, IsLocal: r.IsLocal, Client: c}, nil
	}

	type scored struct {
		row   workerRow
		st    WorkerStatus
		score float64
	}
	results := make([]scored, len(candidates))
	var wg sync.WaitGroup
	for i, r := range candidates {
		wg.Add(1)
		go func(idx int, row workerRow) {
			defer wg.Done()
			st := p.probeRow(ctx, row)
			maxC := st.MaxConcurrency
			if maxC <= 0 {
				maxC = 1
			}
			// Lower score = more available capacity.
			sc := float64(st.ActiveCount+st.QueuedCount) / float64(maxC)
			results[idx] = scored{row: row, st: st, score: sc}
		}(i, r)
	}
	wg.Wait()

	var healthy []scored
	for _, sc := range results {
		if sc.st.Status == "ok" && (sc.st.MaxQueue <= 0 || sc.st.QueuedCount < sc.st.MaxQueue || sc.st.ActiveCount < sc.st.MaxConcurrency) {
			healthy = append(healthy, sc)
		}
	}
	if len(healthy) == 0 {
		// Fall back to any reachable worker if all reported degraded or full.
		for _, sc := range results {
			if sc.st.Status != "unreachable" && sc.st.Status != "disabled" {
				healthy = append(healthy, sc)
			}
		}
	}
	if len(healthy) == 0 {
		return nil, ErrNoHealthyWorker
	}
	sort.SliceStable(healthy, func(i, j int) bool {
		if healthy[i].score != healthy[j].score {
			return healthy[i].score < healthy[j].score
		}
		// Prefer local worker on tie (zero git sync overhead).
		if healthy[i].row.IsLocal != healthy[j].row.IsLocal {
			return healthy[i].row.IsLocal
		}
		return healthy[i].row.Name < healthy[j].row.Name
	})
	best := healthy[0].row
	return &PickedWorker{ID: best.ID, Name: best.Name, IsLocal: best.IsLocal, Client: p.clientForRow(best)}, nil
}
