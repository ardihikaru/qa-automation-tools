package repopool

// GitLab merge requests for spec branches (docs/designs/GITLAB_MERGE_REQUESTS.md §4): a small REST
// v4 client, the write-token gate PRWriteReady, the merge-request open/adopt path, and the text
// neutralisation glSafe / glSafeCommit. The write token reaches only the allowed host, only over
// https with TLS verified, never through a redirect or a proxy.

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// glClient is the GitLab REST client. Tests inject dial and rootCAs only, so the redirect, proxy
// and timeout policy under test is the production one (§4.1).
type glClient struct {
	dial    func(ctx context.Context, network, addr string) (net.Conn, error) // nil = net.Dialer
	rootCAs *x509.CertPool                                                    // nil = system roots
}

var gl = &glClient{}

const glMaxBody = 1 << 20

var errGLTransport = errors.New("gitlab transport")

func (c *glClient) httpClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:           nil,
		TLSClientConfig: &tls.Config{RootCAs: c.rootCAs, MinVersion: tls.VersionTLS12},
	}
	if c.dial != nil {
		tr.DialContext = c.dial
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// do sends one request with the token and decodes a JSON answer into out on 2xx. It returns the
// status; err is errGLTransport (wrapped) for a transport failure, a timeout, a body over 1 MiB or
// malformed JSON on a 2xx. A body or a token never appears in an error.
func (c *glClient) do(ctx context.Context, timeout time.Duration, host, token, method, rawPath, rawQuery string, body, out any) (int, error) {
	if !hostAllowed(host) || !strings.HasPrefix(rawPath, "/api/v4/") {
		return 0, errors.New("gitlab: request refused before sending")
	}
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return 0, errors.New("gitlab: bad path")
	}
	u := &url.URL{Scheme: "https", Host: host, Path: path, RawPath: rawPath, RawQuery: rawQuery}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, errors.New("gitlab: bad request")
	}
	req.Header.Set("PRIVATE-TOKEN", token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient(timeout).Do(req)
	if err != nil {
		return 0, errGLTransport
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, glMaxBody+1))
	if err != nil || len(data) > glMaxBody {
		return resp.StatusCode, errGLTransport
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, errGLTransport
		}
	}
	return resp.StatusCode, nil
}

// glStatusErr maps a non-2xx answer or a transport error to the gate sentinels (§4.3).
func glStatusErr(status int, err error) error {
	switch {
	case err != nil && (status == 0 || (status >= 200 && status < 300)):
		return ErrGitHostUnreachable
	case status >= 300 && status < 400:
		return ErrGitHostRedirected
	case status == 429 || status >= 500:
		return ErrGitHostUnreachable
	case status >= 400:
		return ErrWriteTokenRejected
	case err != nil:
		return ErrGitHostUnreachable
	}
	return nil
}

type glUser struct {
	ID int64 `json:"id"`
}
type glMember struct {
	AccessLevel int    `json:"access_level"`
	State       string `json:"state"`
}
type glProject struct {
	ID                        int64  `json:"id"`
	Archived                  bool   `json:"archived"`
	MergeRequestsAccessLevel  string `json:"merge_requests_access_level"`
	RepositoryAccessLevel     string `json:"repository_access_level"`
	AutocloseReferencedIssues bool   `json:"autoclose_referenced_issues"`
}
type glTokenSelf struct {
	Active    bool     `json:"active"`
	Revoked   bool     `json:"revoked"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expires_at"`
}
type glMR struct {
	IID             int64  `json:"iid"`
	SourceProjectID int64  `json:"source_project_id"`
	TargetProjectID int64  `json:"target_project_id"`
	SourceBranch    string `json:"source_branch"`
	TargetBranch    string `json:"target_branch"`
	Author          struct {
		ID int64 `json:"id"`
	} `json:"author"`
}
type glBranch struct {
	Commit struct {
		ID string `json:"id"`
	} `json:"commit"`
}

// ---- Gate (§4.4) ----

type gateEntry struct {
	projectID, userID int64
	err               error
	at                time.Time
}

var (
	gateCache sync.Map // key: gateKey(host, segs)
	now       = time.Now

	gateOKFor   = 5 * time.Minute
	gateFailFor = 30 * time.Second

	dailyMu  sync.Mutex
	dailyLog = map[string]string{}
)

func gateKey(host string, segs []string) string {
	return strings.ToLower(host) + "/" + strings.ToLower(strings.Join(segs, "/"))
}

// logDaily logs msg once a day per key.
func logDaily(key, msg string) {
	day := now().Format("2006-01-02")
	dailyMu.Lock()
	defer dailyMu.Unlock()
	if dailyLog[key] == day {
		return
	}
	dailyLog[key] = day
	log.Print(msg)
}

// PRWriteReady reports whether the tool may push and open a merge request for repoURL: nil for a
// GitHub repo, ErrNotGitHub for a repo on no allowed host, else the cached gate probe (§4.4).
func PRWriteReady(ctx context.Context, repoURL string) error {
	return prWriteReady(ctx, repoURL, false)
}

// PRWriteReadyFresh is PRWriteReady without the cache (at approval and before publish, §5.3).
func PRWriteReadyFresh(ctx context.Context, repoURL string) error {
	return prWriteReady(ctx, repoURL, true)
}

func prWriteReady(ctx context.Context, repoURL string, fresh bool) error {
	if IsGitHub(repoURL) {
		return nil
	}
	_, _, err := gateProbe(ctx, repoURL, fresh)
	return err
}

// gitlabProjectID returns the project id and the token user's id for repoURL, from the gate cache
// or the cached probe.
func gitlabProjectID(ctx context.Context, repoURL string) (projectID, userID int64, err error) {
	return gateProbe(ctx, repoURL, false)
}

func gateProbe(ctx context.Context, repoURL string, fresh bool) (int64, int64, error) {
	host, segs, ok := parseHostURL(strings.TrimSpace(repoURL))
	if !ok {
		return 0, 0, ErrNotGitHub
	}
	token := os.Getenv(WriteTokenEnvName(host))
	if token == "" {
		return 0, 0, &HostError{Kind: ErrNoWriteToken, Host: host}
	}
	key := gateKey(host, segs)
	if !fresh {
		if v, ok := gateCache.Load(key); ok {
			e := v.(gateEntry)
			ttl := gateOKFor
			if e.err != nil {
				ttl = gateFailFor
			}
			if now().Sub(e.at) < ttl {
				return e.projectID, e.userID, e.err
			}
		}
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	pid, uid, err := gl.probe(pctx, host, segs, token)
	if err != nil {
		err = wrapHost(err, host, "", 0)
	}
	if ctx.Err() != nil && err != nil {
		return 0, 0, err // the caller's own context: never cached
	}
	gateCache.Store(key, gateEntry{projectID: pid, userID: uid, err: err, at: now()})
	return pid, uid, err
}

// probe runs the four calls of §4.2 with the write token.
func (c *glClient) probe(ctx context.Context, host string, segs []string, token string) (int64, int64, error) {
	const t = 10 * time.Second
	var self glTokenSelf
	st, err := c.do(ctx, t, host, token, http.MethodGet, "/api/v4/personal_access_tokens/self", "", nil, &self)
	if e := glStatusErr(st, err); e != nil {
		return 0, 0, e
	}
	if !self.Active || self.Revoked || !hasScopes(self.Scopes, "api", "write_repository") {
		return 0, 0, ErrWriteTokenRejected
	}
	if self.ExpiresAt != "" {
		logDaily("exp:"+host, "git host "+host+": write token expires "+self.ExpiresAt)
	}
	var user glUser
	st, err = c.do(ctx, t, host, token, http.MethodGet, "/api/v4/user", "", nil, &user)
	if e := glStatusErr(st, err); e != nil {
		return 0, 0, e
	}
	path := strings.Join(segs, "/")
	var proj glProject
	st, err = c.do(ctx, t, host, token, http.MethodGet, "/api/v4/projects/"+url.PathEscape(path), "", nil, &proj)
	if e := glStatusErr(st, err); e != nil {
		return 0, 0, e
	}
	if proj.ID <= 0 || proj.Archived || proj.RepositoryAccessLevel == "disabled" || proj.MergeRequestsAccessLevel == "disabled" {
		return 0, 0, ErrWriteTokenRejected
	}
	if proj.AutocloseReferencedIssues {
		logDaily("ac:"+host+"/"+path, "git host "+host+": project "+path+" auto-closes referenced issues; turn it off (GITLAB_MERGE_REQUESTS.md §8 step 3)")
	}
	var mem glMember
	st, err = c.do(ctx, t, host, token, http.MethodGet,
		"/api/v4/projects/"+strconv.FormatInt(proj.ID, 10)+"/members/all/"+strconv.FormatInt(user.ID, 10), "", nil, &mem)
	if e := glStatusErr(st, err); e != nil {
		return 0, 0, e
	}
	if mem.AccessLevel < 30 || mem.State != "active" {
		return 0, 0, ErrWriteTokenRejected
	}
	return proj.ID, user.ID, nil
}

func hasScopes(have []string, want ...string) bool {
	set := map[string]bool{}
	for _, s := range have {
		set[s] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

// ---- Merge request (§4.2) ----

// mrLookupWindow and mrLookupEvery bound the lookup after a failed POST: until 70 s after the POST
// was sent, beyond GitLab's 60 s request timeout (tests shorten them).
var (
	mrLookupWindow = 70 * time.Second
	mrLookupEvery  = 5 * time.Second
	mrPostTimeout  = 30 * time.Second
)

// openMR opens a merge request from head into base on repoURL's project, or adopts the tool's own
// open one (409, or after a timeout / 5xx), and returns the URL the tool builds (G5).
func (c *glClient) openMR(ctx context.Context, repoURL, base, head, title, body, sha string) (string, error) {
	host, segs, ok := parseHostURL(strings.TrimSpace(repoURL))
	if !ok {
		return "", &HostError{Kind: ErrOriginUnsafe, Branch: head}
	}
	token := os.Getenv(WriteTokenEnvName(host))
	if token == "" {
		return "", &HostError{Kind: ErrNoWriteToken, Host: host, Branch: head}
	}
	pid, uid, err := gitlabProjectID(ctx, repoURL)
	if err != nil {
		return "", wrapHost(err, host, head, 0)
	}
	mrURL := func(iid int64) string {
		return "https://" + host + "/" + strings.Join(segs, "/") + "/-/merge_requests/" + strconv.FormatInt(iid, 10)
	}
	t := clip(glSafe(title), 255)
	d := glSafe(body)
	base64 := "/api/v4/projects/" + strconv.FormatInt(pid, 10)
	adopt := func(iid int64) string {
		st, err := c.do(ctx, 10*time.Second, host, token, http.MethodPut, base64+"/merge_requests/"+strconv.FormatInt(iid, 10), "",
			map[string]any{"title": t, "description": d}, nil)
		if err != nil || st < 200 || st >= 300 {
			log.Printf("git host %s: adopted merge request !%d: refreshing its text failed (status %d)", host, iid, st)
		}
		return mrURL(iid)
	}
	sent := now()
	var created glMR
	st, err := c.do(ctx, mrPostTimeout, host, token, http.MethodPost, base64+"/merge_requests", "",
		map[string]any{"source_branch": head, "target_branch": base, "title": t, "description": d, "remove_source_branch": true}, &created)
	switch {
	case err == nil && (st == http.StatusCreated || st == http.StatusOK) && created.IID > 0:
		return mrURL(created.IID), nil
	case err == nil && st == http.StatusConflict:
		iid, found, mismatch, lerr := c.lookupMR(ctx, host, token, pid, uid, base, head, sha)
		switch {
		case lerr != nil:
			return "", wrapHost(lerr, host, head, 0)
		case found:
			return adopt(iid), nil
		}
		_ = mismatch
		return "", &HostError{Kind: ErrMROpenConflict, Host: host, Branch: head}
	case err == nil && st >= 300 && st < 400:
		return "", &HostError{Kind: ErrGitHostRedirected, Host: host, Branch: head}
	case err == nil && (st == 401 || st == 403 || st == 404):
		return "", &HostError{Kind: ErrWriteTokenRejected, Host: host, Branch: head}
	case err == nil && st >= 400 && st < 500 && st != 429:
		return "", &HostError{Kind: ErrMRRefused, Host: host, Branch: head, Status: st}
	}
	// A timeout, a transport error, a 429 or a 5xx: the merge request may still be created.
	deadline := sent.Add(mrLookupWindow)
	for {
		iid, found, mismatch, lerr := c.lookupMR(ctx, host, token, pid, uid, base, head, sha)
		switch {
		case lerr != nil && !errors.Is(lerr, ErrGitHostUnreachable):
			return "", wrapHost(lerr, host, head, 0)
		case lerr == nil && found:
			return adopt(iid), nil
		case lerr == nil && mismatch:
			return "", &HostError{Kind: ErrMROpenConflict, Host: host, Branch: head}
		}
		if !now().Add(mrLookupEvery).Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return "", &HostError{Kind: ErrGitHostUnreachable, Host: host, Branch: head, AfterPost: true}
		case <-time.After(mrLookupEvery):
		}
	}
	return "", &HostError{Kind: ErrGitHostUnreachable, Host: host, Branch: head, AfterPost: true}
}

// lookupMR finds the tool's own open merge request from head into base: same project on both
// sides, authored by the token user, and the branch head equals the pushed sha. mismatch is true
// when an open merge request exists that is not the tool's.
func (c *glClient) lookupMR(ctx context.Context, host, token string, pid, uid int64, base, head, sha string) (iid int64, found, mismatch bool, err error) {
	q := url.Values{}
	q.Set("state", "opened")
	q.Set("source_branch", head)
	q.Set("target_branch", base)
	base64 := "/api/v4/projects/" + strconv.FormatInt(pid, 10)
	var mrs []glMR
	st, derr := c.do(ctx, 10*time.Second, host, token, http.MethodGet, base64+"/merge_requests", q.Encode(), nil, &mrs)
	if e := glStatusErr(st, derr); e != nil {
		return 0, false, false, e
	}
	if len(mrs) == 0 {
		return 0, false, false, nil
	}
	var br glBranch
	st, derr = c.do(ctx, 10*time.Second, host, token, http.MethodGet, base64+"/repository/branches/"+url.PathEscape(head), "", nil, &br)
	if e := glStatusErr(st, derr); e != nil {
		return 0, false, false, e
	}
	var match []int64
	for _, m := range mrs {
		if m.SourceProjectID == pid && m.TargetProjectID == pid && m.Author.ID == uid && br.Commit.ID == sha {
			match = append(match, m.IID)
		}
	}
	if len(match) == 1 {
		return match[0], true, false, nil
	}
	return 0, false, true, nil
}

// ---- Text neutralisation (§4.5) ----

const zw = "​"

var (
	glMentionRe = regexp.MustCompile(`@([A-Za-z0-9_])`)
	glCloseRe   = regexp.MustCompile(`(?i)\b(clos|fix|resolv|implement)(e[sd]?|es|ing|ed|s)?\b`)
	glCloseWord = map[string]bool{
		"close": true, "closes": true, "closed": true, "closing": true,
		"fix": true, "fixes": true, "fixed": true, "fixing": true,
		"resolve": true, "resolves": true, "resolved": true, "resolving": true,
		"implement": true, "implements": true, "implemented": true, "implementing": true,
	}
)

// glSafe neutralises GitLab quick actions, mentions and closing keywords in a title or description.
func glSafe(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "/") {
			cut := len(line) - len(trimmed)
			lines[i] = line[:cut] + zw + trimmed
		}
	}
	s = strings.Join(lines, "\n")
	s = glMentionRe.ReplaceAllString(s, "@"+zw+"$1")
	return glBreakKeywords(s)
}

// glSafeCommit neutralises closing keywords only (a quick action or a mention does nothing in a
// commit message; a closing keyword closes an issue once the commit reaches the default branch).
func glSafeCommit(s string) string { return glBreakKeywords(s) }

func glBreakKeywords(s string) string {
	idx := glCloseRe.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		word := s[m[0]:m[1]]
		if !glCloseWord[strings.ToLower(word)] {
			continue
		}
		split := m[3] // end of group 1
		b.WriteString(s[last:split])
		b.WriteString(zw)
		last = split
	}
	b.WriteString(s[last:])
	return b.String()
}

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
