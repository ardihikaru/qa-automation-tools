package buildinfo

import "testing"

func TestResolve(t *testing.T) {
	noVCS := func() vcsStamp { return vcsStamp{} }
	vcs := func() vcsStamp {
		return vcsStamp{revision: "e72537eccf9f92dc4c4108209a6376f4a9c57857", time: "2026-12-05T08:11:09Z", modified: true}
	}

	cases := []struct {
		name              string
		ldCommit, ldBuilt string
		vcs               func() vcsStamp
		want              Info
	}{
		{"ldflags win over VCS", "abc1234def", "2026-12-06T01:00:00Z", vcs, Info{Commit: "abc1234", BuiltAt: "2026-12-06T01:00:00Z"}},
		{"VCS fallback", "", "", vcs, Info{Commit: "e72537e", BuiltAt: "2026-12-05T08:11:09Z", Dirty: true}},
		{"ldflags commit only keeps VCS out", "abc1234", "", vcs, Info{Commit: "abc1234", BuiltAt: unknown}},
		{"nothing known", "", "", noVCS, Info{Commit: unknown, BuiltAt: unknown}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolve(tc.ldCommit, tc.ldBuilt, tc.vcs); got != tc.want {
				t.Fatalf("resolve() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
