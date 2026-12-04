package gaossync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProbe(t *testing.T) {
	good := "gaos_" + strings.Repeat("g", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/products" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+good {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"products":[]}`))
	}))
	defer srv.Close()
	ctx := context.Background()
	if ok, note := Probe(ctx, srv.URL+"/api/v1", good, 2*time.Second); !ok {
		t.Fatalf("good token: %s", note)
	}
	bad := "gaos_" + strings.Repeat("b", 32)
	ok, note := Probe(ctx, srv.URL+"/api/v1", bad, 2*time.Second)
	if ok || strings.Contains(note, bad) || strings.Contains(note, srv.URL) {
		t.Fatalf("bad token: %v %q", ok, note)
	}
	if ok, _ := Probe(ctx, srv.URL+"/api/v1", "short", time.Second); ok {
		t.Fatal("an invalid token is refused before any call")
	}
}
