package cmdmatch

import "testing"

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, argv []string
		want          bool
	}{
		{[]string{"pnpm", "-C", "studio", "test"}, []string{"pnpm", "-C", "studio", "test"}, true},
		{[]string{"pnpm", "-C", "studio", "test"}, []string{"/usr/bin/pnpm", "-C", "studio", "test", "--", "x"}, true},
		{[]string{"pnpm", "-C", "studio", "test"}, []string{"pnpm", "-C", "site", "test"}, false},
		{[]string{"pnpm", "test"}, []string{"pnpm", "--filter", "web", "test"}, true},
		{[]string{"pnpm", "test"}, []string{"pnpm", "x", "--to", "test"}, false},
		{[]string{"go", "test"}, []string{"go", "vet"}, false},
		{[]string{"*.test"}, []string{"./core.test", "-test.v"}, true},
		{nil, []string{"go"}, false},
	} {
		if got := Match(c.pattern, c.argv); got != c.want {
			t.Errorf("Match(%q, %q) = %v", c.pattern, c.argv, got)
		}
	}
	if Check([]string{"a[", "b"}) == nil {
		t.Error("a bad glob passed Check")
	}
}
