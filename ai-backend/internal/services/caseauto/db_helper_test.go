package caseauto

// Tests for the *.db.ts write rules (CASE_AUTOMATION_AGENT.md §6.2, §6.4).

import "testing"

// TestDBHelperWritable checks who may write a DB helper.
func TestDBHelperWritable(t *testing.T) {
	// The path of an existing-style GraphQL DB helper.
	const rel = "src/api/graphql/his-backend/pharmacy/pharmacy.db.ts"
	// The floor no longer covers DB helpers.
	if IsProtected(rel, nil) {
		t.Fatal("db helper still protected")
	}
	// The contract slice owns the helper on its lane.
	if err := WriteGuard(RoleSlice, rel, 100, GuardScope{Lane: LaneGraphQL}); err != nil {
		t.Fatal(err)
	}
	// With a contract slice running, the spec role still may not touch it.
	if WriteGuard(RoleSpec, rel, 100, GuardScope{Lane: LaneGraphQL, Contract: true}) == nil {
		t.Fatal("spec role wrote the contract layer")
	}
	// A manifest can still protect DB helpers again.
	if !IsProtected(rel, []string{"**/*.db.ts"}) {
		t.Fatal("manifest protection ignored")
	}
}

// TestDBHelperReadOnly checks that added lines of a DB helper cannot write to the database.
func TestDBHelperReadOnly(t *testing.T) {
	const rel = "src/api/graphql/his-backend/pharmacy/pharmacy.db.ts"
	// An existing helper may already write; only new lines are judged.
	old := "import { dbSelect, dbWrite } from '@data/vendor-cases/harness';\nawait dbWrite(`DELETE FROM a`);\n"
	// A read is accepted, including column names that merely contain write words.
	if err := CheckSource(rel, old+"await dbSelect(`SELECT updated_dttm, deleted_by FROM b`);\n", &old, nil); err != nil {
		t.Fatal(err)
	}
	// Every kind of added write is refused.
	for _, line := range []string{
		"await dbWrite(q);",
		"await dbSelect(`DELETE FROM b`);",
		"await dbSelect(`UPDATE b SET x = 1`);",
		"await dbSelect(`update b t\n set x = 1`);",
		"await dbSelect(`INSERT INTO b VALUES (1)`);",
		"await dbSelect(`DROP TABLE b`);",
	} {
		if CheckSource(rel, old+line+"\n", &old, nil) == nil {
			t.Errorf("accepted: %s", line)
		}
	}
}
