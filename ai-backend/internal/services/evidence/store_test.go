package evidence

import (
	"testing"
	"time"
)

func TestSignAndVerifyToken(t *testing.T) {
	dir := t.TempDir()
	s, err := New(nil, Config{
		Dir:           dir,
		TokenTTL:      30 * time.Minute,
		SigningSecret: []byte("test-signing-secret-32-bytes-long!!"),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	tok := s.SignToken("ev-1234567890abcdef", now)

	if !s.VerifyToken("ev-1234567890abcdef", tok, now.Add(5*time.Minute)) {
		t.Fatal("expected valid token to verify")
	}
	if s.VerifyToken("ev-different0000000", tok, now.Add(5*time.Minute)) {
		t.Fatal("expected token for another evidence ID to be rejected")
	}
	if s.VerifyToken("ev-1234567890abcdef", tok+"x", now.Add(5*time.Minute)) {
		t.Fatal("expected tampered token to be rejected")
	}
	if s.VerifyToken("ev-1234567890abcdef", tok, now.Add(31*time.Minute)) {
		t.Fatal("expected expired token to be rejected")
	}
	if s.VerifyToken("ev-1234567890abcdef", "", now) {
		t.Fatal("expected empty token to be rejected")
	}
}

func TestWithURLs(t *testing.T) {
	dir := t.TempDir()
	s, err := New(nil, Config{Dir: dir, SigningSecret: []byte("secret-key")})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	now := time.Now().UTC()
	rec := s.WithURLs(Record{ID: "ev-abcdef0123456789"}, now)
	if rec.PlayURL == "" || rec.DownloadURL == "" {
		t.Fatalf("expected signed URLs, got %+v", rec)
	}
}
