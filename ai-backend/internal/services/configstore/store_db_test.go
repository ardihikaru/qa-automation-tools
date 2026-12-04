package configstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/testdb"
)

// Needs QA_TEST_MYSQL_DSN (skipped otherwise).
func TestStoreDB(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	st := &Store{DB: d, Key: mustKey(t, fakeKeyA)}
	actor := Actor{ID: "u-admin", Name: "boss", IP: "192.0.2.1"}

	if err := st.Put(ctx, ScopeServer, "GH_TOKEN", fakeVal, actor, ActionSet, "GH_TOKEN"); err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(ctx, ScopeServer, "GH_TOKEN")
	if err != nil || got != fakeVal {
		t.Fatalf("get: %v", err)
	}
	// The raw row never holds the value.
	var raw []byte
	if err := d.QueryRow(ctx, `SELECT ciphertext FROM config_values WHERE scope='server' AND k='GH_TOKEN'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fakeVal) {
		t.Fatal("plaintext in the table")
	}
	metas, err := st.List(ctx, ScopeServer)
	if err != nil || len(metas) != 1 || metas[0].UpdatedBy != "boss" || metas[0].Version == "" {
		t.Fatalf("list %+v %v", metas, err)
	}
	v1 := metas[0].Version
	if err := st.Put(ctx, ScopeServer, "GH_TOKEN", fakeVal+"2", actor, ActionSet, "GH_TOKEN"); err != nil {
		t.Fatal(err)
	}
	metas, _ = st.List(ctx, ScopeServer)
	if metas[0].Version == v1 {
		t.Fatal("version must change on every write")
	}
	// Another key cannot read it.
	other := &Store{DB: d, Key: mustKey(t, fakeKeyB)}
	if _, err := other.Get(ctx, ScopeServer, "GH_TOKEN"); !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("other key: %v", err)
	}
	// Disabled store cannot write.
	if err := (&Store{DB: d}).Put(ctx, ScopeServer, "X", "y", actor, ActionSet, "X"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("disabled put: %v", err)
	}
	ok, err := st.Delete(ctx, ScopeServer, "GH_TOKEN", actor, "GH_TOKEN")
	if err != nil || !ok {
		t.Fatalf("delete %v %v", ok, err)
	}
	if ok, _ := st.Delete(ctx, ScopeServer, "GH_TOKEN", actor, "GH_TOKEN"); ok {
		t.Fatal("second delete must report nothing deleted")
	}
	if _, err := st.Get(ctx, ScopeServer, "GH_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := st.RecordRestart(ctx, actor); err != nil {
		t.Fatal(err)
	}
	entries, err := st.Audit(ctx, "", 50)
	if err != nil || len(entries) != 4 {
		t.Fatalf("audit %d %v", len(entries), err)
	}
	if entries[0].Action != ActionRestart || entries[1].Action != ActionClear || entries[3].Action != ActionSet {
		t.Fatalf("audit order %+v", entries)
	}
	// The audit table has no column that could hold a value.
	rows, err := d.Query(ctx, `SELECT * FROM config_audit`)
	if err != nil {
		t.Fatal(err)
	}
	cols, _ := rows.Columns()
	for rows.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		_ = rows.Scan(ptrs...)
		for _, v := range vals {
			if b, ok := v.([]byte); ok && strings.Contains(string(b), "fake-value") {
				t.Fatal("audit row holds a value")
			}
		}
	}
	rows.Close()
}
