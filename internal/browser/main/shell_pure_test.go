//go:build js && wasm

// Pure shell logic tested without touching the DOM. Run with
// ./scripts/run-wasm-tests.sh; see tabid_test.go for why the build tag exists.
package browsermain

import (
	"reflect"
	"testing"
)

func TestAllPermissions(t *testing.T) {
	if got := allPermissions(0); len(got) != 0 {
		t.Errorf("allPermissions(0) = %v, want empty", got)
	}
	if got, want := allPermissions(3), []bool{true, true, true}; !reflect.DeepEqual(got, want) {
		t.Errorf("allPermissions(3) = %v, want %v", got, want)
	}
}

func TestRolePermissions(t *testing.T) {
	cases := []struct {
		name string
		role GrainRole
		n    int
		want []bool
	}{
		{"empty", GrainRole{}, 0, []bool{}},
		{"shorter list is padded false", GrainRole{Permissions: []bool{true, false}}, 4, []bool{true, false, false, false}},
		{"longer list is truncated", GrainRole{Permissions: []bool{true, true, true}}, 2, []bool{true, true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rolePermissions(tc.role, tc.n); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("rolePermissions(%v, %d) = %v, want %v", tc.role.Permissions, tc.n, got, tc.want)
			}
		})
	}
}

func TestMarketCategories(t *testing.T) {
	apps := []MarketEntry{
		{Categories: []string{" productivity ", "ollama", ""}},
		{Categories: []string{"notes", "productivity"}},
	}
	want := []string{"notes", "ollama", "productivity"}
	if got := marketCategories(apps); !reflect.DeepEqual(got, want) {
		t.Errorf("marketCategories = %v, want %v", got, want)
	}
}

func TestFilterMarketEntries(t *testing.T) {
	apps := []MarketEntry{
		{AppID: "aaa", Name: "Wekan", Tagline: "Kanban board", Categories: []string{"productivity"}},
		{AppID: "bbb", Name: "Davros", Tagline: "File storage", Categories: []string{"files"}},
		{AppID: "ccc", Name: "EtherCalc", Tagline: "Spreadsheet", Categories: []string{"Productivity"}},
	}

	got := filterMarketEntries(apps, "  BOARD ", "")
	if len(got) != 1 || got[0].AppID != "aaa" {
		t.Errorf("query filter = %v, want only aaa", got)
	}

	got = filterMarketEntries(apps, "", "productivity")
	if len(got) != 2 || got[0].AppID != "aaa" || got[1].AppID != "ccc" {
		t.Errorf("category filter = %v, want aaa and ccc", got)
	}

	got = filterMarketEntries(apps, "files", "productivity")
	if len(got) != 0 {
		t.Errorf("query+category filter = %v, want none", got)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("héllo", 2); got != "hé" {
		t.Errorf("truncateRunes(\"héllo\", 2) = %q, want %q", got, "hé")
	}
	if got := truncateRunes("abc", 10); got != "abc" {
		t.Errorf("truncateRunes(\"abc\", 10) = %q, want \"abc\"", got)
	}
}

func TestEatPrefix(t *testing.T) {
	s := "/grain/abc"
	if !eatPrefix(&s, "/grain/") || s != "abc" {
		t.Errorf("eatPrefix(/grain/) left %q, want abc", s)
	}
	if eatPrefix(&s, "/grain/") || s != "abc" {
		t.Errorf("eatPrefix with no match changed %q", s)
	}
}

func TestServerAddr(t *testing.T) {
	sa := ServerAddr{Host: "example.com", TLS: true}
	root := sa.Root()
	if got := root.String(); got != "https://example.com" {
		t.Errorf("Root() = %q", got)
	}
	sub := sa.Subdomain("ui-abc")
	if got := sub.String(); got != "https://ui-abc.example.com" {
		t.Errorf("Subdomain() = %q", got)
	}
	plain := ServerAddr{Host: "localhost:8000"}
	plainRoot := plain.Root()
	if got := plainRoot.String(); got != "http://localhost:8000" {
		t.Errorf("plain Root() = %q", got)
	}
}
