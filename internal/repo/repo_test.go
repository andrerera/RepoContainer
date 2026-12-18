package repo

import "testing"

func TestParse(t *testing.T) {
	c := NewClient("", "", []string{"gitlab.kampus.ac.id"})
	cases := []struct {
		in, provider, owner, name, branch string
		wantErr                           bool
	}{
		{in: "https://github.com/gin-gonic/gin", provider: "github", owner: "gin-gonic", name: "gin"},
		{in: "github.com/vercel/next.js.git", provider: "github", owner: "vercel", name: "next.js"},
		{in: "https://github.com/a/b/tree/dev/src", provider: "github", owner: "a", name: "b", branch: "dev"},
		{in: "git@github.com:a/b.git", provider: "github", owner: "a", name: "b"},
		{in: "https://gitlab.com/group/sub/proj/-/tree/main", provider: "gitlab", owner: "group/sub", name: "proj", branch: "main"},
		{in: "https://gitlab.kampus.ac.id/x/y", provider: "gitlab", owner: "x", name: "y"},
		{in: "https://bitbucket.org/a/b", wantErr: true},
		{in: "https://github.com/onlyowner", wantErr: true},
		{in: "", wantErr: true},
	}
	for _, tc := range cases {
		r, err := c.Parse(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%q: diharapkan error", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: error tak terduga: %v", tc.in, err)
			continue
		}
		if r.Provider != tc.provider || r.Owner != tc.owner || r.Name != tc.name || r.Branch != tc.branch {
			t.Errorf("%q: dapat %s %s/%s@%s", tc.in, r.Provider, r.Owner, r.Name, r.Branch)
		}
	}
}
