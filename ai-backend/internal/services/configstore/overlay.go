package configstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"sort"
	"time"
)

// BootState is what the server applied at start: it lets the API report pending changes.
type BootState struct {
	BootID   string
	BootedAt time.Time
	// Enabled is false when no key is loaded or the DB is missing; Reason says why.
	Enabled bool
	Reason  string
	KeyID   string
	// Versions is the version of every server row seen at boot (applied or not).
	Versions map[string]string
	// Failed maps a server key that was stored but not applied to the reason (never a value).
	Failed map[string]string
	// Applied lists the keys whose stored value was set over the env.
	Applied []string
	// BaseEnv is the deploy env value of every registry key before the overlay.
	BaseEnv map[string]string
}

// NewBootID returns 16 random hex characters.
func NewBootID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// SnapshotEnv reads the deploy env value of every fixed key and every git host token name in the
// environment, before the overlay changes them.
func SnapshotEnv(environ []string, getenv func(string) string) map[string]string {
	out := map[string]string{}
	for _, e := range fixed {
		out[e.Key] = getenv(e.Key)
	}
	for _, kv := range environ {
		for i := 0; i < len(kv); i++ {
			if kv[i] == '=' {
				if k := kv[:i]; IsHostTokenKey(k) {
					out[k] = kv[i+1:]
				}
				break
			}
		}
	}
	return out
}

// Apply opens each server row and sets it over the environment. It is pure apart from setenv, so
// tests drive it without a DB. A row that cannot be opened is skipped (the env value stays) and
// reported in Failed by key name and reason only.
func Apply(key *Key, rows []Row, setenv func(k, v string) error) (applied []string, versions, failed map[string]string) {
	versions, failed = map[string]string{}, map[string]string{}
	for _, r := range rows {
		versions[r.Key] = r.Version
		if !Applicable(r.Key) {
			failed[r.Key] = "not an editable key"
			continue
		}
		if key == nil {
			failed[r.Key] = ErrDisabled.Error()
			continue
		}
		if r.KeyID != key.ID() {
			failed[r.Key] = ErrKeyMismatch.Error()
			continue
		}
		v, err := key.Open(ScopeServer, r.Key, r.Nonce, r.Ciphertext)
		if err != nil {
			failed[r.Key] = ErrUndecryptable.Error()
			continue
		}
		if err := setenv(r.Key, string(v)); err != nil {
			failed[r.Key] = "could not be set in the environment"
			continue
		}
		applied = append(applied, r.Key)
	}
	return applied, versions, failed
}

// Boot runs the overlay for the server: it loads the key from the environment, applies every
// stored server value with os.Setenv and returns the boot state. st is nil-safe for the DB (no DB =
// disabled). Only key names are logged.
func Boot(ctx context.Context, store *Store) *BootState {
	bs := &BootState{BootID: NewBootID(), BootedAt: time.Now().UTC(), Versions: map[string]string{}, Failed: map[string]string{},
		BaseEnv: SnapshotEnv(os.Environ(), os.Getenv)}
	key, kerr := LoadKey(os.Getenv(EnvKey))
	switch {
	case store == nil || store.DB == nil:
		bs.Reason = "database not connected"
	case errors.Is(kerr, ErrNoKey):
		bs.Reason = ErrNoKey.Error()
	case kerr != nil:
		bs.Reason = ErrBadKey.Error()
	default:
		bs.Enabled = true
		bs.KeyID = key.ID()
		store.Key = key
	}
	if bs.Enabled {
		log.Printf("   config storage: enabled (key id %s)", bs.KeyID)
	} else {
		log.Printf("   config storage: disabled (%s)", bs.Reason)
	}
	if store == nil || store.DB == nil {
		return bs
	}
	rows, err := store.Rows(ctx, ScopeServer)
	if err != nil {
		// The table may not exist yet (migration not run): nothing to apply.
		log.Printf("   config storage: stored values not read (%s)", errClass(err))
		return bs
	}
	var k *Key
	if bs.Enabled {
		k = key
	}
	bs.Applied, bs.Versions, bs.Failed = Apply(k, rows, os.Setenv)
	for name, why := range bs.Failed {
		log.Printf("   config storage: %s not applied (%s)", name, why)
	}
	log.Printf("   config storage: %d stored server values applied", len(bs.Applied))
	return bs
}

// errClass keeps driver errors out of the log line (they may quote SQL, never values, but keep it short).
func errClass(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// Pending returns the server keys whose current version differs from the boot snapshot.
func (b *BootState) Pending(current []Meta) []string {
	if b == nil {
		return nil
	}
	now := map[string]string{}
	for _, m := range current {
		now[m.Key] = m.Version
	}
	var out []string
	for k, v := range now {
		if b.Versions[k] != v {
			out = append(out, k)
		}
	}
	for k := range b.Versions {
		if _, ok := now[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
