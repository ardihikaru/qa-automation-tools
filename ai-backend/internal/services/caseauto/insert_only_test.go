package caseauto

import (
	"strings"
	"testing"
)

// fixtureSrc is a trimmed copy of the automation repo's src/fixtures/api.fixtures.ts shape.
const fixtureSrc = `import { test as base, type APIRequestContext } from '@playwright/test';
import { env } from '@config/env';
import { HisBackendUserClient, loginAsRole } from '@api/graphql/his-backend/user/user.client';
import { chartCredentials } from '@utils/credentials';

type SignedInHisBackendClients = {
  user: HisBackendUserClient;
};

export const test = base.extend({
  hisBackend: async ({ anonymousContext }, use) => {
    const request = await anonymousContext();
    const { token } = await loginAsRole(request, 'x');
    await use({
      user: new HisBackendUserClient(request, token),
    });
  },
});
`

const fixturePath = "src/fixtures/api.fixtures.ts"

// insertOnlyCtx is a spec-role write context in which the fixture existed and was served in full.
func insertOnlyCtx(protected ...string) WriteContext {
	return WriteContext{
		Role:       RoleSpec,
		Guard:      GuardScope{Code: "TC-AUDLOG-010", Kind: "be", Lane: LaneGraphQL, Protected: protected},
		Original:   func(rel string) ([]byte, bool) { return []byte(fixtureSrc), rel == fixturePath },
		Created:    map[string]bool{},
		ServedFull: map[string]bool{fixturePath: true},
	}
}

// addLogAudit returns the fixture with the log-audit client wired in by added lines only.
func addLogAudit() string {
	s := strings.Replace(fixtureSrc,
		"import { chartCredentials } from '@utils/credentials';\n",
		"import { chartCredentials } from '@utils/credentials';\nimport { HisBackendLogAuditClient } from '@api/graphql/his-backend/logaudit/logaudit.client';\n", 1)
	s = strings.Replace(s, "  user: HisBackendUserClient;\n", "  user: HisBackendUserClient;\n  logAudit: HisBackendLogAuditClient;\n", 1)
	return strings.Replace(s, "      user: new HisBackendUserClient(request, token),\n",
		"      user: new HisBackendUserClient(request, token),\n      logAudit: new HisBackendLogAuditClient(request, token),\n", 1)
}

func TestInsertOnlyFixtureAcceptsAddedLines(t *testing.T) {
	err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: addLogAudit()}}, insertOnlyCtx())
	if err != nil {
		t.Fatalf("added lines refused: %v", err)
	}
}

func TestInsertOnlyFixtureRefusesChangedLine(t *testing.T) {
	c := strings.Replace(addLogAudit(), "'x'", "'admin'", 1)
	err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: c}}, insertOnlyCtx())
	if err == nil || !strings.Contains(err.Error(), "insert-only") {
		t.Fatalf("changed line must be refused as insert-only, got %v", err)
	}
}

func TestInsertOnlyFixtureRefusesRemovedLine(t *testing.T) {
	c := strings.Replace(addLogAudit(), "import { chartCredentials } from '@utils/credentials';\n", "", 1)
	if err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: c}}, insertOnlyCtx()); err == nil {
		t.Fatal("removed line must be refused")
	}
}

func TestInsertOnlyFixtureRefusesDeniedImport(t *testing.T) {
	c := strings.Replace(addLogAudit(), "type SignedIn", "import { reportCredentials } from '@utils/credentials2';\n\ntype SignedIn", 1)
	if err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: c}}, insertOnlyCtx()); err == nil {
		t.Fatal("added credential import must be refused")
	}
}

func TestInsertOnlyFixtureRefusesNonContractImport(t *testing.T) {
	c := strings.Replace(addLogAudit(), "type SignedIn", "import { x } from '@api/core/http';\n\ntype SignedIn", 1)
	if err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: c}}, insertOnlyCtx()); err == nil {
		t.Fatal("added non-contract import must be refused")
	}
}

func TestInsertOnlyFixtureNeedsServedFull(t *testing.T) {
	wc := insertOnlyCtx()
	wc.ServedFull = map[string]bool{}
	if err := CheckReply([]GeneratedFile{{Path: fixturePath, Content: addLogAudit()}}, wc); err == nil {
		t.Fatal("a fixture not served in full must be refused")
	}
}

func TestInsertOnlyOnlyForSpecRoleAndApiFixture(t *testing.T) {
	g := GuardScope{Code: "TC-AUDLOG-010", Kind: "be", Lane: LaneGraphQL}
	if err := WriteGuard(RoleSpec, fixturePath, 100, g); err != nil {
		t.Fatalf("spec role must reach the api fixture: %v", err)
	}
	if err := WriteGuard(RoleSlice, fixturePath, 100, g); err == nil || !strings.HasPrefix(err.Error(), "protected:") {
		t.Fatalf("slice role must stay blocked, got %v", err)
	}
	if err := WriteGuard(RoleSpec, "src/fixtures/web.fixtures.ts", 100, g); err == nil {
		t.Fatal("web.fixtures.ts must stay protected")
	}
	g.Protected = []string{"src/fixtures/**"}
	if err := WriteGuard(RoleSpec, fixturePath, 100, g); err == nil {
		t.Fatal("a manifest.protected pattern must win over insert-only")
	}
}

func TestOnlyInserted(t *testing.T) {
	if err := OnlyInserted("a\nb\n", "a\nx\nb\ny\n"); err != nil {
		t.Fatal(err)
	}
	if err := OnlyInserted("a\nb\n", "b\na\n"); err == nil {
		t.Fatal("reordered lines must be refused")
	}
}
