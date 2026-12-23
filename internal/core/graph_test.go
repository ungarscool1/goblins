package core

import (
	"slices"
	"testing"
)

func TestSharedArea(t *testing.T) {
	for _, c := range []struct {
		a, b []string
		want string
	}{
		{[]string{"internal/api"}, []string{"internal/api/server.go"}, "internal/api/server.go"},
		{[]string{"internal/api/server.go"}, []string{"internal"}, "internal/api/server.go"},
		{[]string{"internal/api"}, []string{"internal/apix", "docs"}, ""},
		{[]string{WholeRepository}, []string{"docs"}, "docs"},
		{[]string{"a"}, nil, ""},
	} {
		if got := SharedArea(c.a, c.b); got != c.want {
			t.Errorf("%v and %v: %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

func TestCleanAreas(t *testing.T) {
	got := CleanAreas([]string{" Docs/ ", "docs", "./a//b", "../x", "/etc", "", "src/**/*.go",
		"*.md", "a\nb", "c`d"})
	if want := []string{".", "a/b", "docs", "src"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBehindMeasuresTheLongestChain(t *testing.T) {
	g := WaitGraph{"b": {"a"}, "c": {"b"}, "d": {"a"}, "x": {"y"}}
	got := g.Behind()
	if got["a"] != 2 || got["b"] != 1 || got["c"] != 0 || got["y"] != 1 {
		t.Fatalf("got %v", got)
	}
	// The store refuses cycles, but reading one must still end.
	WaitGraph{"a": {"b"}, "b": {"a"}}.Behind()
}
