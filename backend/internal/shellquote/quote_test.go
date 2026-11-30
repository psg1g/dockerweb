package shellquote

import "testing"

func TestQuote(t *testing.T) {
	cases := map[string]string{
		"":            "''",
		"abc":         "'abc'",
		"a b":         "'a b'",
		"x; rm -rf ~": "'x; rm -rf ~'",
		"$(id)":       "'$(id)'",
		"it's":        `'it'\''s'`,
		"`id`":        "'`id`'",
	}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestJoin(t *testing.T) {
	got := Join("docker", "rm", "a b")
	want := "'docker' 'rm' 'a b'"
	if got != want {
		t.Fatalf("Join = %s, want %s", got, want)
	}
}
