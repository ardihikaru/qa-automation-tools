// Package buildinfo reports which commit this binary was built from.
//
// Release images set the values at link time:
//
//	go build -ldflags "-X github.com/qa-automation/ai-backend/internal/buildinfo.commit=<sha> \
//	                   -X github.com/qa-automation/ai-backend/internal/buildinfo.builtAt=<RFC3339>"
//
// When they are not set (go run / go build inside a git checkout), the VCS
// stamp Go embeds in the binary is used instead. Otherwise both read "unknown".
package buildinfo

import (
	"runtime/debug"
	"sync"
)

const unknown = "unknown"

// Set with -ldflags -X. Must stay plain string vars.
var (
	commit  = ""
	builtAt = ""
)

// Info is the build identity reported by /health.
type Info struct {
	Commit  string // short commit SHA, "unknown" when not known
	BuiltAt string // RFC3339 UTC build (or commit) time, "unknown" when not known
	Dirty   bool   // the build had uncommitted changes (VCS stamp only)
}

var (
	once   sync.Once
	cached Info
)

// Get returns the build identity. It is computed once.
func Get() Info {
	once.Do(func() { cached = resolve(commit, builtAt, readVCS) })
	return cached
}

type vcsStamp struct {
	revision, time string
	modified       bool
}

func readVCS() vcsStamp {
	var s vcsStamp
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return s
	}
	for _, kv := range bi.Settings {
		switch kv.Key {
		case "vcs.revision":
			s.revision = kv.Value
		case "vcs.time":
			s.time = kv.Value
		case "vcs.modified":
			s.modified = kv.Value == "true"
		}
	}
	return s
}

func resolve(ldCommit, ldBuiltAt string, vcs func() vcsStamp) Info {
	info := Info{Commit: shortSHA(ldCommit), BuiltAt: ldBuiltAt}
	if info.Commit == "" {
		s := vcs()
		info.Commit = shortSHA(s.revision)
		info.Dirty = s.modified && info.Commit != ""
		if info.BuiltAt == "" {
			info.BuiltAt = s.time
		}
	}
	if info.Commit == "" {
		info.Commit = unknown
	}
	if info.BuiltAt == "" {
		info.BuiltAt = unknown
	}
	return info
}

func shortSHA(s string) string {
	if len(s) > 7 {
		return s[:7]
	}
	return s
}
