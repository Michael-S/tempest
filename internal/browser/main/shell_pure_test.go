//go:build js && wasm

// Pure shell logic tested without touching the DOM. Run with
// ./scripts/run-wasm-tests.sh; see tabid_test.go for why the build tag exists.
package browsermain

import (
	"encoding/json"
	"reflect"
	"testing"

	"zenhack.net/go/tempest/internal/common/types"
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

func TestMarketUpToDateAction(t *testing.T) {
	cases := []struct {
		name       string
		entry      MarketEntry
		installing bool
		want       marketAction
	}{
		{"installing wins", MarketEntry{UpToDate: true}, true, marketActionInstalling},
		{"up to date", MarketEntry{InstalledVersion: "7", UpToDate: true}, false, marketActionUpToDate},
		{"installed not current", MarketEntry{InstalledVersion: "7"}, false, marketActionUpdate},
		{"not installed", MarketEntry{}, false, marketActionInstall},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := marketInstallAction(tc.entry, tc.installing); got != tc.want {
				t.Fatalf("marketInstallAction = %v, want %v", got, tc.want)
			}
		})
	}

	// The new listing fields must survive the shell's plain-Go JSON copy.
	var entry MarketEntry
	if err := json.Unmarshal([]byte(`{"appId":"app1","installedVersion":"7","packageId":"pkg1","latestAppVersion":0,"upToDate":true}`), &entry); err != nil {
		t.Fatalf("unmarshal MarketEntry: %v", err)
	}
	if entry.PackageID != "pkg1" || entry.LatestAppVersion == nil || *entry.LatestAppVersion != 0 || !entry.UpToDate {
		t.Fatalf("entry = %+v, want packageId, latestAppVersion 0 and upToDate", entry)
	}
	var missing MarketEntry
	if err := json.Unmarshal([]byte(`{"appId":"app1"}`), &missing); err != nil {
		t.Fatalf("unmarshal MarketEntry: %v", err)
	}
	if missing.LatestAppVersion != nil || missing.UpToDate || missing.PackageID != "" {
		t.Fatalf("entry = %+v, want absent metadata to stay nil/false/empty", missing)
	}

	// M11-02b: an up-to-date entry still offers an explicit Reinstall
	// (Force: true), while normal installs/updates send Force: false.
	payload := marketInstallPayload("app1", "https://example.test/app1.spk", false, true)
	if payload["appId"] != "app1" || payload["url"] != "https://example.test/app1.spk" ||
		payload["global"] != false || payload["force"] != true {
		t.Fatalf("reinstall payload = %+v, want appId/url/global=false/force=true", payload)
	}
}

func TestMarketInstallRequestIncludesAppIDAndForce(t *testing.T) {
	var m Model
	if cmd := (MarketInstall{AppID: "app1", URL: "https://example.test/app1.spk"}).Update(&m); cmd == nil {
		t.Fatal("normal install returned no command")
	}
	normal := marketInstallPayload("app1", "https://example.test/app1.spk", false, false)
	if normal["appId"] != "app1" || normal["force"] != false {
		t.Fatalf("normal payload = %+v, want appId=app1 force=false", normal)
	}

	// The Reinstall message carries Force: true and is tracked in-flight like
	// any other install for the same app (duplicate clicks ignored).
	cmd := (MarketInstall{AppID: "app2", URL: "https://example.test/app2.spk", Force: true}).Update(&m)
	if cmd == nil {
		t.Fatal("reinstall returned no command")
	}
	reinstall := marketInstallPayload("app2", "https://example.test/app2.spk", false, true)
	if reinstall["appId"] != "app2" || reinstall["force"] != true {
		t.Fatalf("reinstall payload = %+v, want appId=app2 force=true", reinstall)
	}
	if dup := (MarketInstall{AppID: "app2", URL: "https://example.test/app2.spk", Force: true}).Update(&m); dup != nil {
		t.Fatal("duplicate reinstall of an in-flight app should be ignored")
	}
}

func TestMarketAllowsConcurrentInstalls(t *testing.T) {
	var m Model

	cmd := (MarketInstall{AppID: "app1", URL: "https://example.test/app1.spk"}).Update(&m)
	if cmd == nil {
		t.Fatal("first MarketInstall returned no command")
	}
	if !m.Market.Installing["app1"] {
		t.Fatalf("Installing = %v, want app1 marked in flight", m.Market.Installing)
	}
	if payload := marketInstallPayload("app1", "https://example.test/app1.spk", false, false); payload["appId"] != "app1" || payload["force"] != false {
		t.Fatalf("install payload = %+v, want appId and force=false", payload)
	}

	cmd = (MarketInstall{AppID: "app2", URL: "https://example.test/app2.spk"}).Update(&m)
	if cmd == nil {
		t.Fatal("second MarketInstall while app1 is installing returned no command")
	}
	if !m.Market.Installing["app1"] || !m.Market.Installing["app2"] {
		t.Fatalf("Installing = %v, want both app1 and app2 in flight", m.Market.Installing)
	}

	if dup := (MarketInstall{AppID: "app1", URL: "https://example.test/app1.spk"}).Update(&m); dup != nil {
		t.Fatal("duplicate install of an in-flight app should be ignored")
	}

	(MarketInstallDone{AppID: "app1"}).Update(&m)
	if m.Market.Installing["app1"] {
		t.Fatal("app1 should be cleared when its install finishes")
	}
	if !m.Market.Installing["app2"] {
		t.Fatal("app2 must stay in flight when app1 finishes")
	}

	(MarketInstallDone{AppID: "app2"}).Update(&m)
	if len(m.Market.Installing) != 0 {
		t.Fatalf("Installing = %v, want empty after all installs finish", m.Market.Installing)
	}
}

func TestGrainRenamedDoesNotResyncOrReload(t *testing.T) {
	id := types.GrainID("grain1")
	m := Model{
		Grains: map[types.GrainID]Grain{
			id: {
				Title:        "Old title",
				RenameInput:  "  New title  ",
				SessionToken: "stable-token",
			},
		},
		OpenGrains: map[types.GrainID]OpenGrain{
			id: {ReloadCount: 2},
		},
	}

	cmd := GrainRenamed{ID: id, Title: "  New title  "}.Update(&m)
	if cmd != nil {
		t.Fatal("GrainRenamed returned a command; a keyring resync reloads the open grain")
	}
	if got := m.Grains[id].Title; got != "New title" {
		t.Fatalf("title = %q, want trimmed %q", got, "New title")
	}
	if got := m.Grains[id].RenameInput; got != "" {
		t.Fatalf("rename input = %q, want cleared", got)
	}
	if got := m.Grains[id].SessionToken; got != "stable-token" {
		t.Fatalf("session token = %q, want unchanged", got)
	}
	if got := m.OpenGrains[id].ReloadCount; got != 2 {
		t.Fatalf("reload count = %d, want unchanged at 2", got)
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
