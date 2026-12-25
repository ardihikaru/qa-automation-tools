#!/usr/bin/env python3
"""Prepare, check and push the resolution of one pull request's merge conflict. See SKILL.md.

  conflict.py prepare <pr-url> <new-dir> [--head SHA --base SHA]   merge the base in; list conflicts
  conflict.py rules   <dir> [--all]     coding-policy rules of the repo's kind for the conflicted files
  conflict.py check   <dir>             gate: markers, unmerged paths, lines lost from either side
  conflict.py push    <dir>             check again, then a normal push to the pull request's branch

It never force-pushes, never merges a pull request and never touches another checkout.
"""
import argparse, difflib, json, os, re, subprocess, sys

PR_RE = re.compile(r"^https://github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)$")
MARKER_RE = re.compile(r"^(<{7}|\|{7}|>{7})( |$)|^={7}$", re.M)


def die(msg, code=1):
    print("ERROR: " + msg, file=sys.stderr)
    sys.exit(code)


def sh(*args, cwd=None, ok=(0,), text=True):
    p = subprocess.run(args, cwd=cwd, capture_output=True, text=text)
    if ok is not None and p.returncode not in ok:
        err = p.stderr if text else p.stderr.decode("utf-8", "replace")
        die(f"{' '.join(args[:4])} … failed: {err.strip()[-600:]}")
    return p


def git(d, *args, **kw):
    return sh("git", "-c", "core.hooksPath=/dev/null", *args, cwd=d, **kw)


def config():
    """Which repositories are of which kind: PR_CONFLICT_REPOS, else the private overlay."""
    path = os.environ.get("PR_CONFLICT_REPOS")
    if not path:
        here = os.path.dirname(os.path.abspath(__file__))
        common = sh("git", "rev-parse", "--path-format=absolute", "--git-common-dir", cwd=here).stdout.strip()
        path = os.path.join(os.path.dirname(common), ".private", "conflict-repos.json")
    try:
        with open(path) as f:
            return json.load(f)["kinds"]
    except FileNotFoundError:
        die(f"no repository map at {path}; copy repos.example.json there and fill it in")


def kind_of(repo):
    hits = [(k, v) for k, v in config().items() if repo in v["repos"]]
    if len(hits) != 1:
        die(f"{repo} is listed under {len(hits)} kinds in the repository map; list it under exactly one")
    return hits[0]


def state_path(d):
    return os.path.join(git(d, "rev-parse", "--absolute-git-dir").stdout.strip(), "pr-conflict.json")


def load(d):
    try:
        with open(state_path(d)) as f:
            return json.load(f)
    except FileNotFoundError:
        die(f"{d} was not made by `conflict.py prepare`")


def index(d):
    """path -> "mode blob" of every merged path in the index."""
    out = {}
    for e in git(d, "ls-files", "-s", "-z").stdout.split("\0"):
        if e:
            meta, path = e.split("\t", 1)
            mode, blob, stage = meta.split()
            if stage == "0":
                out[path] = f"{mode} {blob}"
    return out


def unmerged(d):
    return [p for p in git(d, "diff", "--name-only", "--diff-filter=U", "-z").stdout.split("\0") if p]


def prepare(a):
    m = PR_RE.match(a.pr)
    if not m:
        die("not a GitHub pull request URL")
    if os.path.exists(a.dir):
        die(f"{a.dir} exists already; give a new directory")
    if bool(a.head) != bool(a.base):
        die("--head and --base go together (replay of an old conflict)")
    org, repo, num = m.groups()
    kind, conf = kind_of(repo)
    pr = json.loads(sh("gh", "pr", "view", a.pr, "--json",
                       "state,title,headRefName,headRefOid,baseRefName,isCrossRepository").stdout)
    replay = bool(a.head)
    if not replay:
        if pr["state"] != "OPEN":
            die(f"the pull request is {pr['state']}")
        if pr["isCrossRepository"]:
            die("the pull request comes from a fork; its owner resolves it")
    args = ["git", "clone", "-q", "--no-checkout", "--filter=blob:none"]
    sh(*args, f"git@github.com:{org}/{repo}.git", a.dir)
    head = a.head or pr["headRefOid"]
    if replay:
        git(a.dir, "fetch", "-q", "origin", f"refs/pull/{num}/head")
    base = a.base or git(a.dir, "rev-parse", "origin/" + pr["baseRefName"]).stdout.strip()
    git(a.dir, "checkout", "-q", "-B", pr["headRefName"], head)
    r = git(a.dir, "-c", "user.name=x", "-c", "user.email=x@invalid", "-c", "merge.conflictStyle=diff3",
            "merge", "--no-commit", "--no-ff", base, ok=None)
    conflicts = unmerged(a.dir)
    if r.returncode and not conflicts:
        die("the merge failed without a conflict: " + (r.stderr or r.stdout).strip()[-600:])
    st = {"pr": a.pr, "repo": repo, "kind": kind, "policy": conf["policy"], "branch": pr["headRefName"],
          "base_branch": pr["baseRefName"], "head": git(a.dir, "rev-parse", head).stdout.strip(),
          "base": git(a.dir, "rev-parse", base).stdout.strip(),
          "merge_base": git(a.dir, "merge-base", head, base).stdout.strip(),
          "conflicts": conflicts, "merged": index(a.dir), "replay": replay}
    with open(state_path(a.dir), "w") as f:
        json.dump(st, f)
    print(f"kind: {kind}   policy: {conf['policy']}   pull request: {pr['title']}")
    print(f"branch {st['branch']} ({st['head'][:8]})  +  {st['base_branch']} ({st['base'][:8]}), fork point {st['merge_base'][:8]}")
    if not conflicts:
        up = git(a.dir, "merge-base", "--is-ancestor", base, head, ok=None).returncode == 0
        print("NO CONFLICT: " + ("the branch already contains the base" if up else "the base merges cleanly; commit the merge, then check and push"))
        return
    print(f"{len(conflicts)} conflicted file(s):")
    for p in conflicts:
        print("  " + p)


def scope_re(glob):
    """A path glob (** any depth, * within a folder, {a,b}) as a regex."""
    out = ""
    for tok in re.findall(r"\*\*/|\*\*|\*|\{[^}]*\}|[^*{]+|\{", glob):
        if tok == "**/":
            out += "(?:.*/)?"
        elif tok == "**":
            out += ".*"
        elif tok == "*":
            out += "[^/]*"
        elif tok[0] == "{" and tok[-1] == "}":
            out += "(?:" + "|".join(re.escape(x.strip()) for x in tok[1:-1].split(",")) + ")"
        else:
            out += re.escape(tok)
    return re.compile(out + r"\Z")


def in_scope(rule, repo, paths):
    """Whether a rule covers one of the paths. A scope written as prose ("All Go repositories")
    counts as covering them: a rule too many is cheaper than one missed."""
    for s in rule.get("scope") or ["**"]:
        s = s.strip()
        if " " in s or s == repo:
            return True
        if any(scope_re(s).match(n) for p in paths for n in (f"{repo}/{p}", p)):
            return True
    return False


def rules(a):
    st = load(a.dir)
    raw = sh("gh", "api", "-H", "Accept: application/vnd.github.raw+json", f"repos/{st['policy']}/contents/policies/index.json").stdout
    doc = json.loads(raw)
    active = [r for r in doc["policies"] if r.get("status", "active") == "active"]
    if not active:
        die("the policy index has no active rule")
    use = active if a.all else [r for r in active if in_scope(r, st["repo"], st["conflicts"])]
    print(f"# {st['kind']} coding policy {doc.get('version', '?')} ({st['policy']}): {len(use)} of {len(active)} rules apply\n")
    for r in sorted(use, key=lambda r: r.get("severity") != "blocker"):
        print(f"## {r['id']} [{r.get('severity', 'should-fix')}] {r['title']}\n{r.get('summary', '').strip()}\nExpected: {r.get('expected_fix', '').strip()}\n")


def blob(d, rev, path):
    r = git(d, "show", f"{rev}:{path}", ok=None, text=False)
    return None if r.returncode else r.stdout.decode("utf-8", "replace")


def changed(old, new):
    """(added, removed) lines from old to new, without blank and punctuation-only ones."""
    add, rem = [], []
    for l in difflib.ndiff((old or "").splitlines(), (new or "").splitlines()):
        t = l[2:].strip()
        if re.search(r"\w", t):
            if l.startswith("+ "):
                add.append(t)
            elif l.startswith("- "):
                rem.append(t)
    return add, rem


def gate(d):
    """Prints the findings; returns whether the resolution may be pushed."""
    st, bad, notes = load(d), [], []
    if unmerged(d):
        bad.append("still unmerged (edit, then git add): " + ", ".join(unmerged(d)))
    if git(d, "status", "--porcelain", "--untracked-files=no").stdout.strip() and not bad:
        if git(d, "diff", "--name-only").stdout.strip():
            bad.append("edited files are not staged: " + git(d, "diff", "--name-only").stdout.replace("\n", " "))
        print("note: not committed yet")
    for p in st["conflicts"]:
        full = os.path.join(d, p)
        got = open(full, encoding="utf-8", errors="replace").read() if os.path.isfile(full) else None
        if got and MARKER_RE.search(got):
            bad.append(f"{p}: conflict markers left")
        base = blob(d, st["merge_base"], p)
        have = {l.strip() for l in (got or "").splitlines()}
        for side, rev, other in (("the pull request", st["head"], st["base"]), (st["base_branch"], st["base"], st["head"])):
            add, rem = changed(base, blob(d, rev, p))
            kept = {l.strip() for l in (blob(d, other, p) or "").splitlines()}
            for l in dict.fromkeys(add):
                if l not in have:
                    notes.append(f"{p}: added by {side}, not in the result: {l[:160]}")
            for l in dict.fromkeys(rem):
                if l in have and l in kept and l not in add:
                    notes.append(f"{p}: removed by {side}, still in the result: {l[:160]}")
    now, was = index(d), st["merged"]
    for p in sorted(set(now) | set(was)):
        if p not in st["conflicts"] and now.get(p) != was.get(p):
            notes.append(f"{p}: changed although it had no conflict")
    for b in bad:
        print("FAIL  " + b)
    for n in notes:
        print("EXPLAIN  " + n)
    print("result: " + ("not ready" if bad else "ok" + (f", {len(notes)} point(s) to explain in the report" if notes else "")))
    return not bad


def check(a):
    sys.exit(0 if gate(a.dir) else 2)


def push(a):
    st = load(a.dir)
    if st["replay"]:
        die("this is a replay of an old conflict; nothing to push")
    if not gate(a.dir):
        sys.exit(2)
    if git(a.dir, "status", "--porcelain", "--untracked-files=no").stdout.strip():
        die("commit the merge first")
    for rev, what in ((st["head"], "the pull request's head"), (st["base"], "the base")):
        if git(a.dir, "merge-base", "--is-ancestor", rev, "HEAD", ok=None).returncode:
            die(f"HEAD does not contain {what}; the resolution must be a merge commit, not a rebase")
    git(a.dir, "push", "origin", f"HEAD:refs/heads/{st['branch']}")  # refused by git if the branch moved
    print(f"pushed {git(a.dir, 'rev-parse', '--short', 'HEAD').stdout.strip()} to {st['branch']}: {st['pr']}")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sp = ap.add_subparsers(dest="cmd", required=True)
    p = sp.add_parser("prepare"); p.add_argument("pr"); p.add_argument("dir"); p.add_argument("--head"); p.add_argument("--base"); p.set_defaults(f=prepare)
    p = sp.add_parser("rules"); p.add_argument("dir"); p.add_argument("--all", action="store_true"); p.set_defaults(f=rules)
    p = sp.add_parser("check"); p.add_argument("dir"); p.set_defaults(f=check)
    p = sp.add_parser("push"); p.add_argument("dir"); p.set_defaults(f=push)
    a = ap.parse_args()
    a.f(a)


if __name__ == "__main__":
    main()
