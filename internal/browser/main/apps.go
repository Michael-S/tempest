package browsermain

import (
	"zenhack.net/go/tempest/internal/common/appinfo"
)

// refreshApps rebuilds Model.Apps from the installed packages. Call it after
// any change to Model.Packages; the Apps page never reads Packages directly.
//
// Grouping re-reads every manifest. The package list is small and only
// changes on install/uninstall, so the simplicity is worth more than caching.
func refreshApps(m *Model) {
	pkgs := make([]appinfo.Package, 0, len(m.Packages))
	var warnings []string
	for id, pkg := range m.Packages {
		manifest, err := pkg.Manifest()
		if err != nil {
			warnings = append(warnings, m.L10N.T("apps.unreadable_manifest", id))
			continue
		}
		appID, err := pkg.AppId()
		if err != nil {
			// An external.Package from an older server has no appId
			// field; treat it as a legacy package rather than fail.
			appID = ""
		}
		pkgs = append(pkgs, appinfo.Package{
			ID:       string(id),
			AppID:    appID,
			Version:  manifest.AppVersion(),
			Manifest: manifest,
		})
	}
	var groupWarnings []string
	m.Apps, groupWarnings = appinfo.Group(pkgs)
	warnings = append(warnings, groupWarnings...)
	if m.AppAction == nil {
		m.AppAction = make(map[string]int)
	}
	// Drop selections for apps that are no longer installed, and clamp a
	// selection whose action list shrank (an app update can do that).
	keyed := make(map[string]appinfo.App, len(m.Apps))
	for _, app := range m.Apps {
		keyed[app.Key] = app
	}
	for key := range m.AppAction {
		if _, ok := keyed[key]; !ok {
			delete(m.AppAction, key)
		}
	}
	for _, app := range m.Apps {
		idx := m.AppAction[app.Key]
		if idx < 0 || idx >= len(app.Actions) {
			m.AppAction[app.Key] = 0
		}
	}
	m.AppWarnings = warnings
}
