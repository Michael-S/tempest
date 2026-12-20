package intl

import (
	"encoding/json"
	"testing"
)

func TestCatalogLoadsAndFallsBack(t *testing.T) {
	en := ForLocale("en")
	if got := en.T("common.loading"); got != "Loading..." {
		t.Fatalf("en common.loading = %q, want %q", got, "Loading...")
	}
	if got := en.T("nav.trash_count", 3); got != "Trash (3)" {
		t.Fatalf("en nav.trash_count = %q, want %q", got, "Trash (3)")
	}
	// Unknown locales fall back to the English catalog.
	unknown := ForLocale("zz-ZZ")
	if got := unknown.T("common.loading"); got != "Loading..." {
		t.Fatalf("unknown locale fallback = %q, want %q", got, "Loading...")
	}
	// A missing key returns the key itself.
	if got := en.T("no.such.key"); got != "no.such.key" {
		t.Fatalf("missing key = %q, want key", got)
	}

	// A partial catalog falls back per key to English.
	partial, err := parseCatalog([]byte(`{"greet":"Hallo {0}"}`))
	if err != nil {
		t.Fatal(err)
	}
	l := L10N{locale: "xx", messages: partial, fallback: catalogs[defaultLocale]}
	if got := l.T("greet", "Ada"); got != "Hallo Ada" {
		t.Fatalf("partial translation = %q, want %q", got, "Hallo Ada")
	}
	if got := l.T("common.loading"); got != "Loading..." {
		t.Fatalf("fallback to en = %q, want %q", got, "Loading...")
	}
	// Empty translation values also fall back to English.
	empty, err := parseCatalog([]byte(`{"common.loading":""}`))
	if err != nil {
		t.Fatal(err)
	}
	l = L10N{locale: "xx", messages: empty, fallback: catalogs[defaultLocale]}
	if got := l.T("common.loading"); got != "Loading..." {
		t.Fatalf("empty translation fallback = %q, want %q", got, "Loading...")
	}
}

func TestLocaleNegotiation(t *testing.T) {
	if AvailableLocales() == nil {
		t.Fatal("AvailableLocales returned nil")
	}
	if !Supported("en") || !Supported("en-US") || Supported("zz") {
		t.Fatal("Supported disagrees with the embedded catalogs")
	}
	// Add temporary catalogs so negotiation has somewhere to land besides en.
	for tag, text := range map[string]string{"fr": "Chargement...", "de": "Wird geladen..."} {
		cat, err := parseCatalog([]byte(`{"common.loading":"` + text + `"}`))
		if err != nil {
			t.Fatal(err)
		}
		catalogs[tag] = cat
		defer delete(catalogs, tag)
	}

	cases := []struct {
		header string
		want   string
	}{
		{"", "en"},
		{"fr", "fr"},
		{"fr-CA, en;q=0.8", "fr"},
		{"de;q=0.9, fr;q=0.5", "de"},
		{"fr;q=0, de;q=0.5", "de"},
		{"zz, de;q=0.4", "de"},
		{"zz", "en"},
		{"en-US, fr;q=0.9", "en"},
		{"*", "en"},
		{"fr;q=0.8, fr-CA;q=0.8", "fr"},
	}
	for _, tc := range cases {
		if got := Negotiate(tc.header); got != tc.want {
			t.Errorf("Negotiate(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
	if got := ForLocale("fr-CA").T("common.loading"); got != "Chargement..." {
		t.Errorf("ForLocale(fr-CA).T = %q, want French catalog", got)
	}
}

func TestCatalogJSON(t *testing.T) {
	matched, data, ok := CatalogJSON("en")
	if !ok || matched != "en" {
		t.Fatalf("CatalogJSON(en) = (%q, %v), want (\"en\", true)", matched, ok)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("CatalogJSON(en) produced invalid JSON: %v", err)
	}
	var loading string
	if err := json.Unmarshal(got["common.loading"], &loading); err != nil || loading != "Loading..." {
		t.Errorf("common.loading = %s (%v), want %q", got["common.loading"], err, "Loading...")
	}
	// Plural messages keep their object shape, not a flattened string.
	var plural struct {
		One   string `json:"one"`
		Other string `json:"other"`
	}
	if err := json.Unmarshal(got["share.permission_count"], &plural); err != nil {
		t.Fatalf("plural message is not an object: %s", got["share.permission_count"])
	}
	if plural.One == "" || plural.Other == "" {
		t.Errorf("plural forms = %+v, want both one and other", plural)
	}

	// A primary-subtag match reports the matched catalog.
	if matched, _, ok := CatalogJSON("en-US"); !ok || matched != "en" {
		t.Errorf("CatalogJSON(en-US) = (%q, %v), want (\"en\", true)", matched, ok)
	}

	// An unknown locale falls back to English, with ok reporting the fallback.
	matched, fallbackData, ok := CatalogJSON("zz-ZZ")
	if ok || matched != "en" {
		t.Errorf("CatalogJSON(zz-ZZ) = (%q, %v), want (\"en\", false)", matched, ok)
	}
	if string(fallbackData) != string(data) {
		t.Errorf("fallback catalog differs from English")
	}
}

func TestPluralForms(t *testing.T) {
	cat, err := parseCatalog([]byte(`{
		"items": {"one": "{count} item", "other": "{count} items"},
		"greet": "Hi {name}",
		"pair": "{0}-{1}"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	l := L10N{locale: "en", messages: cat, fallback: cat}
	if got := l.T("items", 1); got != "1 item" {
		t.Errorf("T(items, 1) = %q", got)
	}
	if got := l.T("items", 2); got != "2 items" {
		t.Errorf("T(items, 2) = %q", got)
	}
	if got := l.T("items", 0); got != "0 items" {
		t.Errorf("T(items, 0) = %q", got)
	}
	if got := l.T("items", map[string]any{"count": 1}); got != "1 item" {
		t.Errorf("T(items, map count=1) = %q", got)
	}
	if got := l.T("items", map[string]any{"count": 5}); got != "5 items" {
		t.Errorf("T(items, map count=5) = %q", got)
	}
	if got := l.T("greet", map[string]any{"name": "Ada"}); got != "Hi Ada" {
		t.Errorf("T(greet) = %q", got)
	}
	if got := l.T("pair", "a", "b"); got != "a-b" {
		t.Errorf("T(pair) = %q", got)
	}
	if got := l.T("greet", "Ada"); got != "Hi {name}" {
		t.Errorf("unresolved placeholder = %q, want literal preserved", got)
	}
	// The shipped catalog has at least one plural key, and both forms render.
	en := ForLocale("en")
	if got := en.T("share.permission_count", 1); got != "1 permission" {
		t.Errorf("en plural one = %q", got)
	}
	if got := en.T("share.permission_count", 2); got != "2 permissions" {
		t.Errorf("en plural other = %q", got)
	}
	// Sanity: the catalog parses all messages.
	data, _ := json.Marshal(map[string]string{"k": "v"})
	if _, err := parseCatalog(data); err != nil {
		t.Fatal(err)
	}
}
