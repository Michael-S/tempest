// Package appinfo turns installed package manifests into the presentation
// data the shell's Apps page needs.
//
// It exists separately from internal/browser/main so that the grouping and
// icon-selection logic can be unit-tested on the host: the wasm shell itself
// only builds for GOOS=js and is not covered by ./scripts/run-tests.sh.
package appinfo

import (
	"fmt"
	"sort"
	"strings"

	"capnproto.org/go/capnp/v3"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/appids"
)

// Icon contexts. The manifest stores one icon per context; the shell asks
// the server for one of these names.
const (
	IconAppGrid   = "appGrid"
	IconGrain     = "grain"
	IconMarket    = "market"
	IconMarketBig = "marketBig"
)

// Package is the subset of an installed package that presentation needs.
// Manifest is the decoded sandstorm-manifest stored with the package row.
type Package struct {
	ID       string
	AppID    string
	Version  uint32
	Manifest spk.Manifest
}

// Installed is one installed version of an app.
type Installed struct {
	ID      string
	Version uint32
}

// Action is one manifest action, in manifest order. Index is the action's
// ordinal, which Package.Controller.create expects.
type Action struct {
	Index       int
	Title       string
	NounPhrase  string
	Description string
}

// App is one app in the Apps page: all installed versions of one appId
// (or one legacy package, for rows whose appId is unknown).
type App struct {
	// Key identifies the app for the icon endpoint and for the shell's
	// per-app selection state. It is the appId, or the package id for a
	// legacy package.
	Key string

	// Unknown is true for a legacy package with no appId. The shell labels
	// these "unknown app" instead of guessing from the manifest.
	Unknown bool

	Title            string
	Description      string
	MarketingVersion string
	Website          string

	// Packages is every installed version, newest first. Packages[0] is
	// the version a new grain is created from.
	Packages []Installed

	// Actions are the newest version's manifest actions.
	Actions []Action
}

// Group collapses pkgs into one App per appId. Packages without an appId are
// grouped by package id and marked Unknown, so two unrelated legacy packages
// never merge.
//
// A package whose manifest cannot be read is skipped and reported in the
// returned warnings; one broken install must not break the whole app list.
// The returned slice is sorted by title, with unknown apps last.
func Group(pkgs []Package) ([]App, []string) {
	var warnings []string
	type acc struct {
		app     App
		primary Package
		hasPkg  bool
	}
	groups := make(map[string]*acc)

	for _, p := range pkgs {
		if !capnp.Struct(p.Manifest).IsValid() {
			warnings = append(warnings,
				fmt.Sprintf("package %s has no readable manifest; skipped", p.ID))
			continue
		}
		title, err := localized(p.Manifest.AppTitle())
		if err != nil {
			warnings = append(warnings,
				fmt.Sprintf("package %s has an unreadable title; skipped", p.ID))
			continue
		}

		key := p.AppID
		unknown := key == ""
		if unknown {
			key = p.ID
			title = ""
		} else {
			// Group packages signed with a replacement app ID (Sandstorm's
			// app-ID replacement table) under the canonical ID.
			key = appids.Resolve(key)
		}
		g, ok := groups[key]
		if !ok {
			g = &acc{app: App{Key: key, Unknown: unknown, Title: title}}
			groups[key] = g
		}
		g.app.Packages = append(g.app.Packages, Installed{ID: p.ID, Version: p.Version})
		if !g.hasPkg || newerVersion(p, g.primary) {
			g.primary = p
			g.hasPkg = true
			if !unknown {
				g.app.Title = title
			}
		}
	}

	apps := make([]App, 0, len(groups))
	for _, g := range groups {
		app := g.app
		sort.Slice(app.Packages, func(i, j int) bool {
			if app.Packages[i].Version != app.Packages[j].Version {
				return app.Packages[i].Version > app.Packages[j].Version
			}
			return app.Packages[i].ID < app.Packages[j].ID
		})
		app.Description, app.MarketingVersion, app.Website = metadataText(g.primary.Manifest)
		app.Actions = actions(g.primary.Manifest)
		apps = append(apps, app)
	}

	sort.Slice(apps, func(i, j int) bool {
		if apps[i].Unknown != apps[j].Unknown {
			return !apps[i].Unknown
		}
		ti, tj := strings.ToLower(apps[i].Title), strings.ToLower(apps[j].Title)
		if ti != tj {
			return ti < tj
		}
		return apps[i].Key < apps[j].Key
	})
	return apps, warnings
}

// newerVersion reports whether a should be the presentation source instead of
// b: higher appVersion wins, package id breaks ties so the result is stable.
func newerVersion(a, b Package) bool {
	if a.Version != b.Version {
		return a.Version > b.Version
	}
	return a.ID > b.ID
}

// metadataText reads the marketing fields. Every field is optional, so a
// manifest with no Metadata section yields empty strings rather than an
// error.
func metadataText(m spk.Manifest) (description, marketingVersion, website string) {
	var err error
	marketingVersion, err = localized(m.AppMarketingVersion())
	if err != nil {
		marketingVersion = ""
	}
	md, err := m.Metadata()
	if err != nil {
		return "", marketingVersion, ""
	}
	description, _ = localized(md.Description())
	website, _ = md.Website()
	return description, marketingVersion, website
}

// actions reads the manifest's actions, in order. An action whose text fails
// to decode keeps its index with empty labels rather than shifting later
// actions, because the index is what the create call carries.
func actions(m spk.Manifest) []Action {
	list, err := m.Actions()
	if err != nil {
		return nil
	}
	ret := make([]Action, list.Len())
	for i := 0; i < list.Len(); i++ {
		def := list.At(i)
		title, _ := localized(def.Title())
		nounPhrase, _ := localized(def.NounPhrase())
		description, _ := localized(def.Description())
		ret[i] = Action{
			Index:       i,
			Title:       title,
			NounPhrase:  nounPhrase,
			Description: description,
		}
	}
	return ret
}

// localized resolves a LocalizedText accessor's default text. A null
// LocalizedText is an empty string, not an error.
func localized(text util.LocalizedText, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if !capnp.Struct(text).IsValid() {
		return "", nil
	}
	return text.DefaultText()
}

// Title returns the manifest's app title, or "" when the manifest is
// unreadable. The admin apps page uses it as the human-facing app name; a
// failed decode must not hide the package row.
func Title(m spk.Manifest) string {
	if !capnp.Struct(m).IsValid() {
		return ""
	}
	title, err := localized(m.AppTitle())
	if err != nil {
		return ""
	}
	return title
}

// Icon returns the manifest's icon data for context, plus its media type.
// ok is false when the manifest has no usable icon for that context.
//
// Icons are embedded in the manifest (an SVG text or PNG bytes), not files on
// disk: Tempest's capnp/package.capnp Metadata.Icon is a union of svg and
// png, unlike Sandstorm's StaticAsset-based versions. There is therefore no
// path to validate or traverse.
func Icon(m spk.Manifest, context string) (data []byte, contentType string, ok bool) {
	md, err := m.Metadata()
	if err != nil {
		return nil, "", false
	}
	icons := md.Icons()

	var candidates []spk.Metadata_Icon
	add := func(icon spk.Metadata_Icon, err error) {
		if err == nil && icon.IsValid() {
			candidates = append(candidates, icon)
		}
	}
	// Fall back the way Sandstorm does: a missing context uses the appGrid
	// icon, and marketBig prefers market over appGrid.
	switch context {
	case IconAppGrid:
		add(icons.AppGrid())
	case IconGrain:
		add(icons.Grain())
		add(icons.AppGrid())
	case IconMarket:
		add(icons.Market())
		add(icons.AppGrid())
	case IconMarketBig:
		add(icons.MarketBig())
		add(icons.Market())
		add(icons.AppGrid())
	default:
		return nil, "", false
	}

	for _, icon := range candidates {
		switch icon.Which() {
		case spk.Metadata_Icon_Which_svg:
			svg, err := icon.Svg()
			if err != nil || svg == "" {
				continue
			}
			return []byte(svg), "image/svg+xml; charset=utf-8", true
		case spk.Metadata_Icon_Which_png:
			png := spk.Metadata_Icon_png(icon)
			// Prefer the high-DPI image: the <img> is sized in CSS
			// pixels, so the 2x version stays crisp and is still
			// correct on 1x displays.
			if data, err := png.Dpi2x(); err == nil && len(data) > 0 {
				return data, "image/png", true
			}
			if data, err := png.Dpi1x(); err == nil && len(data) > 0 {
				return data, "image/png", true
			}
		}
	}
	return nil, "", false
}
