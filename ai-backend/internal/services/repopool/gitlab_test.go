package repopool

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// resetGateCache clears the gate cache and restores the clock (tests only, GITLAB_MERGE_REQUESTS.md §4.4).
func resetGateCache(t testing.TB) {
	t.Helper()
	gateCache.Range(func(k, _ any) bool { gateCache.Delete(k); return true })
	now = time.Now
	dailyMu.Lock()
	dailyLog = map[string]string{}
	dailyMu.Unlock()
}

// fakeGL is a fake GitLab on example.com (the name the httptest certificate carries).
type fakeGL struct {
	mu       sync.Mutex
	srv      *httptest.Server
	self     glTokenSelf
	user     glUser
	project  glProject
	member   glMember
	status   map[string]int // path -> forced status
	mrs      []glMR
	branch   string // commit id of the branch
	post     func(w http.ResponseWriter, r *http.Request) bool
	posted   map[string]any
	put      map[string]any
	rawPaths []string
	calls    int
}

const glTestHost = "example.com"
const glTestRepo = "https://example.com/Group/Sub/Monorepo.git"

func newFakeGL(t *testing.T) *fakeGL {
	t.Helper()
	resetGateCache(t)
	t.Cleanup(func() { resetGateCache(t) })
	withGitHosts(t, glTestHost)
	t.Setenv(WriteTokenEnvName(glTestHost), fakeToken)
	f := &fakeGL{
		self:    glTokenSelf{Active: true, Scopes: []string{"api", "write_repository"}, ExpiresAt: "2099-01-01"},
		user:    glUser{ID: 7},
		project: glProject{ID: 42, MergeRequestsAccessLevel: "enabled", RepositoryAccessLevel: "enabled"},
		member:  glMember{AccessLevel: 30, State: "active"},
		status:  map[string]int{},
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	addr := f.srv.Listener.Addr().String()
	old := *gl
	gl.rootCAs = pool
	gl.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	t.Cleanup(func() { *gl = old })
	return f
}

func (f *fakeGL) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls++
	f.rawPaths = append(f.rawPaths, r.URL.EscapedPath())
	if r.Header.Get("PRIVATE-TOKEN") != fakeToken {
		f.mu.Unlock()
		w.WriteHeader(401)
		return
	}
	p := r.URL.EscapedPath()
	if st, ok := f.status[p]; ok {
		f.mu.Unlock()
		if st >= 300 && st < 400 {
			w.Header().Set("Location", "https://example.com/elsewhere")
		}
		w.WriteHeader(st)
		return
	}
	f.mu.Unlock()
	js := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	switch {
	case p == "/api/v4/personal_access_tokens/self":
		js(f.self)
	case p == "/api/v4/user":
		js(f.user)
	case p == "/api/v4/projects/Group%2FSub%2FMonorepo":
		js(f.project)
	case p == "/api/v4/projects/42/members/all/7":
		js(f.member)
	case p == "/api/v4/projects/42/merge_requests" && r.Method == http.MethodPost:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.posted = body
		hook := f.post
		f.mu.Unlock()
		if hook != nil && hook(w, r) {
			return
		}
		w.WriteHeader(201)
		js(glMR{IID: 5})
	case p == "/api/v4/projects/42/merge_requests" && r.Method == http.MethodGet:
		f.mu.Lock()
		mrs := f.mrs
		f.mu.Unlock()
		js(mrs)
	case strings.HasPrefix(p, "/api/v4/projects/42/merge_requests/") && r.Method == http.MethodPut:
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.put = body
		f.mu.Unlock()
		js(map[string]any{})
	case strings.HasPrefix(p, "/api/v4/projects/42/repository/branches/"):
		b := glBranch{}
		b.Commit.ID = f.branch
		js(b)
	default:
		w.WriteHeader(404)
	}
}

func TestWriteTokenEnvName(t *testing.T) {
	if got := WriteTokenEnvName("git.example-1.com"); got != "QA_GIT_WRITE_TOKEN__GIT_EXAMPLE_1_COM" {
		t.Fatal(got)
	}
}

func TestTokenValuesIncludesWriteTokens(t *testing.T) {
	withGitHosts(t, "git.example.com")
	t.Setenv(TokenEnvName("git.example.com"), "read-value")
	t.Setenv(WriteTokenEnvName("git.example.com"), "write-value")
	got := strings.Join(TokenValues(), ",")
	if !strings.Contains(got, "read-value") || !strings.Contains(got, "write-value") {
		t.Fatal(got)
	}
}

func TestGlSafeGolden(t *testing.T) {
	for in, want := range map[string]string{
		"/approve":                              zw + "/approve",
		"  /merge now":                          "  " + zw + "/merge now",
		"a /approve b":                          "a /approve b",
		"a /close b":                            "a /clos" + zw + "e b",
		"ping @alice":                           "ping @" + zw + "alice",
		"Closes #12":                            "Clos" + zw + "es #12",
		"CLOSES #12":                            "CLOS" + zw + "ES #12",
		"closes #1, #2 and grp/p#3":             "clos" + zw + "es #1, #2 and grp/p#3",
		"Fixes issue #4":                        "Fix" + zw + "es issue #4",
		"Resolves https://h/g/p/-/work_items/9": "Resolv" + zw + "es https://h/g/p/-/work_items/9",
		"Fixes ABC-1":                           "Fix" + zw + "es ABC-1",
		"fix the fixture":                       "fix" + zw + " the fixture",
		"#12 alone":                             "#12 alone",
		"implemented it\n/label ~x":             "implement" + zw + "ed it\n" + zw + "/label ~x",
		"closing remarks; resolving; Implements x": "clos" + zw + "ing remarks; resolv" + zw + "ing; Implement" + zw + "s x",
	} {
		if got := glSafe(in); got != want {
			t.Errorf("glSafe(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGlSafeCommitOnlyKeywords(t *testing.T) {
	if got := glSafeCommit("/approve @bob Closes #1"); got != "/approve @bob Clos"+zw+"es #1" {
		t.Fatal(got)
	}
}

func TestGlSafeClip(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes
	if got := clip(glSafe(long), 255); len(got) > 255 || !strings.HasPrefix(long, got) || len(got)%2 != 0 {
		t.Fatalf("len %d", len(got))
	}
}

func TestGitLabClientRefusesRedirect(t *testing.T) {
	f := newFakeGL(t)
	f.status["/api/v4/user"] = 302
	st, err := gl.do(context.Background(), 5*time.Second, glTestHost, fakeToken, http.MethodGet, "/api/v4/user", "", nil, &glUser{})
	if err != nil || st != 302 {
		t.Fatalf("st=%d err=%v (a redirect must not be followed)", st, err)
	}
	if glStatusErr(st, err) != ErrGitHostRedirected {
		t.Fatal("3xx must map to ErrGitHostRedirected")
	}
}

func TestGitLabClientRefusesUnknownHostAndHTTP(t *testing.T) {
	newFakeGL(t)
	if _, err := gl.do(context.Background(), time.Second, "other.example.org", fakeToken, http.MethodGet, "/api/v4/user", "", nil, nil); err == nil {
		t.Fatal("unknown host must be refused")
	}
	if _, err := gl.do(context.Background(), time.Second, glTestHost, fakeToken, http.MethodGet, "/user", "", nil, nil); err == nil {
		t.Fatal("a path outside /api/v4 must be refused")
	}
}

func TestGitLabClientCapsBody(t *testing.T) {
	f := newFakeGL(t)
	f.self.ExpiresAt = strings.Repeat("x", glMaxBody+10)
	st, err := gl.do(context.Background(), 5*time.Second, glTestHost, fakeToken, http.MethodGet, "/api/v4/personal_access_tokens/self", "", nil, &glTokenSelf{})
	if !errors.Is(err, errGLTransport) || glStatusErr(st, err) != ErrGitHostUnreachable {
		t.Fatalf("st=%d err=%v", st, err)
	}
}

func TestGitLabClientKeepsEscapedPath(t *testing.T) {
	f := newFakeGL(t)
	if err := PRWriteReady(context.Background(), glTestRepo); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range f.rawPaths {
		if p == "/api/v4/projects/Group%2FSub%2FMonorepo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("paths %v", f.rawPaths)
	}
}

func TestPRWriteReady(t *testing.T) {
	ctx := context.Background()
	t.Run("github", func(t *testing.T) {
		resetGateCache(t)
		if err := PRWriteReady(ctx, "https://github.com/o/r"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unknown host", func(t *testing.T) {
		resetGateCache(t)
		withGitHosts(t, "")
		if err := PRWriteReady(ctx, "https://git.nowhere.example/g/r"); !errors.Is(err, ErrNotGitHub) {
			t.Fatal(err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		newFakeGL(t)
		t.Setenv(WriteTokenEnvName(glTestHost), "")
		err := PRWriteReady(ctx, glTestRepo)
		if !errors.Is(err, ErrNoWriteToken) || !strings.Contains(err.Error(), "QA_GIT_WRITE_TOKEN__EXAMPLE_COM") {
			t.Fatal(err)
		}
	})
	rejected := map[string]func(f *fakeGL){
		"inactive":        func(f *fakeGL) { f.self.Active = false },
		"missing scope":   func(f *fakeGL) { f.self.Scopes = []string{"api"} },
		"level 20":        func(f *fakeGL) { f.member.AccessLevel = 20 },
		"member inactive": func(f *fakeGL) { f.member.State = "blocked" },
		"mr disabled":     func(f *fakeGL) { f.project.MergeRequestsAccessLevel = "disabled" },
		"archived":        func(f *fakeGL) { f.project.Archived = true },
		"repo disabled":   func(f *fakeGL) { f.project.RepositoryAccessLevel = "disabled" },
		"401":             func(f *fakeGL) { f.status["/api/v4/user"] = 401 },
	}
	for name, mut := range rejected {
		t.Run(name, func(t *testing.T) {
			f := newFakeGL(t)
			mut(f)
			if err := PRWriteReady(ctx, glTestRepo); !errors.Is(err, ErrWriteTokenRejected) {
				t.Fatalf("got %v", err)
			}
		})
	}
	t.Run("429 and 3xx", func(t *testing.T) {
		f := newFakeGL(t)
		f.status["/api/v4/user"] = 429
		if err := PRWriteReady(ctx, glTestRepo); !errors.Is(err, ErrGitHostUnreachable) {
			t.Fatal(err)
		}
		resetGateCache(t)
		f.status["/api/v4/user"] = 301
		if err := PRWriteReady(ctx, glTestRepo); !errors.Is(err, ErrGitHostRedirected) {
			t.Fatal(err)
		}
	})
	t.Run("autoclose warns and passes", func(t *testing.T) {
		f := newFakeGL(t)
		f.project.AutocloseReferencedIssues = true
		if err := PRWriteReady(ctx, glTestRepo); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cache", func(t *testing.T) {
		f := newFakeGL(t)
		base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
		now = func() time.Time { return base }
		if err := PRWriteReady(ctx, glTestRepo); err != nil {
			t.Fatal(err)
		}
		pid, uid, err := gitlabProjectID(ctx, glTestRepo)
		if err != nil || pid != 42 || uid != 7 {
			t.Fatalf("pid=%d uid=%d err=%v", pid, uid, err)
		}
		calls := f.calls
		f.self.Active = false
		now = func() time.Time { return base.Add(4 * time.Minute) }
		if err := PRWriteReady(ctx, glTestRepo); err != nil || f.calls != calls {
			t.Fatalf("a success is cached for 5 minutes: err=%v calls=%d/%d", err, f.calls, calls)
		}
		if err := PRWriteReadyFresh(ctx, glTestRepo); !errors.Is(err, ErrWriteTokenRejected) {
			t.Fatalf("fresh bypasses the cache: %v", err)
		}
		calls = f.calls
		f.self.Active = true
		now = func() time.Time { return base.Add(4*time.Minute + 20*time.Second) }
		if err := PRWriteReady(ctx, glTestRepo); !errors.Is(err, ErrWriteTokenRejected) || f.calls != calls {
			t.Fatalf("a failure is cached for 30 seconds: %v", err)
		}
		now = func() time.Time { return base.Add(5 * time.Minute) }
		if err := PRWriteReady(ctx, glTestRepo); err != nil {
			t.Fatalf("after 30 s the failure expires: %v", err)
		}
	})
	t.Run("caller cancel not cached", func(t *testing.T) {
		f := newFakeGL(t)
		f.status["/api/v4/user"] = 503
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if err := PRWriteReady(cctx, glTestRepo); err == nil {
			t.Fatal("want an error")
		}
		delete(f.status, "/api/v4/user")
		if err := PRWriteReady(ctx, glTestRepo); err != nil {
			t.Fatalf("a failure under a cancelled caller context is not cached: %v", err)
		}
	})
}

func shortLookup(t *testing.T) {
	t.Helper()
	w, e, p := mrLookupWindow, mrLookupEvery, mrPostTimeout
	mrLookupWindow, mrLookupEvery, mrPostTimeout = 300*time.Millisecond, 50*time.Millisecond, 2*time.Second
	t.Cleanup(func() { mrLookupWindow, mrLookupEvery, mrPostTimeout = w, e, p })
}

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func ownMR(iid int64) glMR {
	m := glMR{IID: iid, SourceProjectID: 42, TargetProjectID: 42, SourceBranch: "qa-auto/tc-1", TargetBranch: "main"}
	m.Author.ID = 7
	return m
}

func TestGitLabOpenPRCreates(t *testing.T) {
	f := newFakeGL(t)
	url, err := gl.openMR(context.Background(), glTestRepo, "main", "qa-auto/tc-1", "Closes #1 /approve", "/merge\n@all", testSHA)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://example.com/Group/Sub/Monorepo/-/merge_requests/5" {
		t.Fatal(url)
	}
	if f.posted["source_branch"] != "qa-auto/tc-1" || f.posted["target_branch"] != "main" || f.posted["remove_source_branch"] != true {
		t.Fatalf("posted %v", f.posted)
	}
	if f.posted["title"] != "Clos"+zw+"es #1 /approve" || f.posted["description"] != zw+"/merge\n@"+zw+"all" {
		t.Fatalf("posted text %q / %q", f.posted["title"], f.posted["description"])
	}
}

func TestGitLabOpenPROutcomeTable(t *testing.T) {
	ctx := context.Background()
	t.Run("409 own MR adopted", func(t *testing.T) {
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(409); return true }
		f.mrs, f.branch = []glMR{ownMR(9)}, testSHA
		url, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA)
		if err != nil || !strings.HasSuffix(url, "/-/merge_requests/9") {
			t.Fatalf("%s %v", url, err)
		}
	})
	t.Run("409 foreign author", func(t *testing.T) {
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(409); return true }
		m := ownMR(9)
		m.Author.ID = 99
		f.mrs, f.branch = []glMR{m}, testSHA
		if _, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA); !errors.Is(err, ErrMROpenConflict) {
			t.Fatal(err)
		}
	})
	t.Run("409 none", func(t *testing.T) {
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(409); return true }
		if _, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA); !errors.Is(err, ErrMROpenConflict) {
			t.Fatal(err)
		}
	})
	t.Run("5xx then the MR appears", func(t *testing.T) {
		shortLookup(t)
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool {
			go func() {
				time.Sleep(120 * time.Millisecond)
				f.mu.Lock()
				f.mrs = []glMR{ownMR(11)}
				f.mu.Unlock()
			}()
			w.WriteHeader(502)
			return true
		}
		f.branch = testSHA
		url, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA)
		if err != nil || !strings.HasSuffix(url, "/-/merge_requests/11") {
			t.Fatalf("%s %v", url, err)
		}
	})
	t.Run("5xx and nothing found", func(t *testing.T) {
		shortLookup(t)
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(500); return true }
		_, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA)
		if !errors.Is(err, ErrGitHostUnreachable) || !strings.Contains(err.Error(), "qa-auto/tc-1") || !strings.Contains(err.Error(), "A merge request may have been created") {
			t.Fatal(err)
		}
	})
	t.Run("lookup itself redirected", func(t *testing.T) {
		shortLookup(t)
		f := newFakeGL(t)
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(500); return true }
		f.mrs = []glMR{ownMR(3)}
		f.status["/api/v4/projects/42/repository/branches/qa-auto%2Ftc-1"] = 302
		if _, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA); !errors.Is(err, ErrGitHostRedirected) {
			t.Fatal(err)
		}
	})
}

func TestGitLabOpenPRRefusesForkOrOtherBranchHead(t *testing.T) {
	ctx := context.Background()
	for name, mut := range map[string]func(m *glMR, f *fakeGL){
		"fork":       func(m *glMR, _ *fakeGL) { m.SourceProjectID = 77 },
		"other head": func(_ *glMR, f *fakeGL) { f.branch = strings.Repeat("f", 40) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGL(t)
			f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(409); return true }
			m := ownMR(9)
			f.branch = testSHA
			mut(&m, f)
			f.mrs = []glMR{m}
			if _, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA); !errors.Is(err, ErrMROpenConflict) {
				t.Fatal(err)
			}
		})
	}
}

func TestGitLabOpenPRStatusMessages(t *testing.T) {
	ctx := context.Background()
	for st, want := range map[int]error{301: ErrGitHostRedirected, 401: ErrWriteTokenRejected, 403: ErrWriteTokenRejected, 404: ErrWriteTokenRejected, 422: ErrMRRefused} {
		f := newFakeGL(t)
		code := st
		f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(code); return true }
		_, err := gl.openMR(ctx, glTestRepo, "main", "qa-auto/tc-1", "t", "b", testSHA)
		var he *HostError
		if !errors.Is(err, want) || !errors.As(err, &he) || he.Host != glTestHost {
			t.Fatalf("%d: %v", st, err)
		}
		if st == 422 && !strings.Contains(err.Error(), "(422)") {
			t.Fatal(err.Error())
		}
	}
}

func TestGitLabOpenPRAdoptUpdatesText(t *testing.T) {
	f := newFakeGL(t)
	f.post = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(409); return true }
	f.mrs, f.branch = []glMR{ownMR(9)}, testSHA
	if _, err := gl.openMR(context.Background(), glTestRepo, "main", "qa-auto/tc-1", "new title @x", "body", testSHA); err != nil {
		t.Fatal(err)
	}
	if f.put["title"] != "new title @"+zw+"x" || f.put["description"] != "body" {
		t.Fatalf("put %v", f.put)
	}
}
