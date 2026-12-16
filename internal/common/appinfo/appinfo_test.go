package appinfo

import (
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spk "zenhack.net/go/tempest/capnp/package"
)

// newManifest builds a manifest in its own message. The returned Manifest
// keeps the message alive, so tests can use it directly.
func newManifest(t *testing.T) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	m, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	return m
}

func setTitle(t *testing.T, m spk.Manifest, text string) {
	t.Helper()
	lt, err := m.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(text))
}

func setMarketingVersion(t *testing.T, m spk.Manifest, text string) {
	t.Helper()
	lt, err := m.NewAppMarketingVersion()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(text))
}

func setDescription(t *testing.T, m spk.Manifest, text string) {
	t.Helper()
	md, err := m.NewMetadata()
	require.NoError(t, err)
	lt, err := md.NewDescription()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(text))
}

func addAction(t *testing.T, m spk.Manifest, i int, title, nounPhrase string) {
	t.Helper()
	list, err := m.Actions()
	require.NoError(t, err)
	action := list.At(i)
	lt, err := action.NewTitle()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(title))
	np, err := action.NewNounPhrase()
	require.NoError(t, err)
	require.NoError(t, np.SetDefaultText(nounPhrase))
}

func setSVGIcon(t *testing.T, m spk.Manifest, context, svg string) {
	t.Helper()
	md, err := m.NewMetadata()
	require.NoError(t, err)
	icons := md.Icons()
	var icon spk.Metadata_Icon
	switch context {
	case IconAppGrid:
		icon, err = icons.NewAppGrid()
	case IconGrain:
		icon, err = icons.NewGrain()
	case IconMarket:
		icon, err = icons.NewMarket()
	case IconMarketBig:
		icon, err = icons.NewMarketBig()
	}
	require.NoError(t, err)
	require.NoError(t, icon.SetSvg(svg))
}

func setPNGIcon(t *testing.T, m spk.Manifest, context string, dpi1x, dpi2x []byte) {
	t.Helper()
	md, err := m.NewMetadata()
	require.NoError(t, err)
	icons := md.Icons()
	var icon spk.Metadata_Icon
	switch context {
	case IconAppGrid:
		icon, err = icons.NewAppGrid()
	case IconGrain:
		icon, err = icons.NewGrain()
	}
	require.NoError(t, err)
	icon.SetPng()
	png := icon.Png()
	if dpi1x != nil {
		require.NoError(t, png.SetDpi1x(dpi1x))
	}
	if dpi2x != nil {
		require.NoError(t, png.SetDpi2x(dpi2x))
	}
}

func TestGroupPackagesByAppID(t *testing.T) {
	old := newManifest(t)
	setTitle(t, old, "Old App")
	setMarketingVersion(t, old, "0.9")
	setDescription(t, old, "old description")
	// One action, so the list is not empty.
	_, err := old.NewActions(1)
	require.NoError(t, err)
	addAction(t, old, 0, "New document", "document")

	newest := newManifest(t)
	setTitle(t, newest, "Old App")
	setMarketingVersion(t, newest, "1.0")
	setDescription(t, newest, "new description")
	_, err = newest.NewActions(2)
	require.NoError(t, err)
	addAction(t, newest, 0, "New document", "document")
	addAction(t, newest, 1, "Import document", "import")

	apps, warnings := Group([]Package{
		{ID: "pkg1", AppID: "app1", Version: 1, Manifest: old},
		{ID: "pkg2", AppID: "app1", Version: 2, Manifest: newest},
	})
	assert.Empty(t, warnings)
	require.Len(t, apps, 1)
	app := apps[0]
	assert.Equal(t, "app1", app.Key)
	assert.False(t, app.Unknown)
	assert.Equal(t, "Old App", app.Title)
	assert.Equal(t, "1.0", app.MarketingVersion, "metadata comes from the newest version")
	assert.Equal(t, "new description", app.Description)
	assert.Equal(t, []Installed{
		{ID: "pkg2", Version: 2},
		{ID: "pkg1", Version: 1},
	}, app.Packages, "versions are newest first")
	require.Len(t, app.Actions, 2)
	assert.Equal(t, "New document", app.Actions[0].Title)
	assert.Equal(t, "document", app.Actions[0].NounPhrase)
	assert.Equal(t, 1, app.Actions[1].Index)
}

func TestAppInfoGroupsReplacementAppIds(t *testing.T) {
	const (
		mediaWikiOld = "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70"
		mediaWikiNew = "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0"
	)
	old := newManifest(t)
	setTitle(t, old, "MediaWiki")
	setMarketingVersion(t, old, "1.35")
	setDescription(t, old, "old description")

	newest := newManifest(t)
	setTitle(t, newest, "MediaWiki")
	setMarketingVersion(t, newest, "1.42")
	setDescription(t, newest, "new description")

	apps, warnings := Group([]Package{
		{ID: "pkg-old", AppID: mediaWikiOld, Version: 1, Manifest: old},
		{ID: "pkg-new", AppID: mediaWikiNew, Version: 2, Manifest: newest},
	})
	assert.Empty(t, warnings)
	require.Len(t, apps, 1, "replacement app IDs must group as one app")
	app := apps[0]
	assert.Equal(t, mediaWikiNew, app.Key, "the canonical replacement ID is the group key")
	assert.False(t, app.Unknown)
	assert.Equal(t, "MediaWiki", app.Title)
	assert.Equal(t, "1.42", app.MarketingVersion)
	assert.Equal(t, "new description", app.Description)
	assert.Equal(t, []Installed{
		{ID: "pkg-new", Version: 2},
		{ID: "pkg-old", Version: 1},
	}, app.Packages, "individual package versions stay visible, newest first")
}

func TestGroupLegacyPackagesStaySeparate(t *testing.T) {
	a := newManifest(t)
	setTitle(t, a, "Same Title")
	b := newManifest(t)
	setTitle(t, b, "Same Title")

	apps, warnings := Group([]Package{
		{ID: "pkg-a", Version: 1, Manifest: a},
		{ID: "pkg-b", Version: 1, Manifest: b},
	})
	assert.Empty(t, warnings)
	require.Len(t, apps, 2, "an empty appId must not merge unrelated packages")
	for _, app := range apps {
		assert.True(t, app.Unknown)
		assert.Empty(t, app.Title, "the shell supplies the 'unknown app' label")
		assert.Contains(t, []string{"pkg-a", "pkg-b"}, app.Key)
	}
}

func TestGroupSkipsBrokenManifest(t *testing.T) {
	good := newManifest(t)
	setTitle(t, good, "Good App")

	apps, warnings := Group([]Package{
		{ID: "pkg-broken", AppID: "broken", Version: 1, Manifest: spk.Manifest{}},
		{ID: "pkg-good", AppID: "good", Version: 1, Manifest: good},
	})
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "pkg-broken")
	require.Len(t, apps, 1)
	assert.Equal(t, "Good App", apps[0].Title)
}

func TestIconSVG(t *testing.T) {
	m := newManifest(t)
	setSVGIcon(t, m, IconAppGrid, "<svg>grid</svg>")

	data, contentType, ok := Icon(m, IconAppGrid)
	require.True(t, ok)
	assert.Equal(t, "<svg>grid</svg>", string(data))
	assert.Equal(t, "image/svg+xml; charset=utf-8", contentType)
}

func TestIconGrainFallsBackToAppGrid(t *testing.T) {
	m := newManifest(t)
	setSVGIcon(t, m, IconAppGrid, "<svg>grid</svg>")

	data, _, ok := Icon(m, IconGrain)
	require.True(t, ok)
	assert.Equal(t, "<svg>grid</svg>", string(data))
}

func TestIconPNGPrefersHiDPI(t *testing.T) {
	m := newManifest(t)
	setPNGIcon(t, m, IconAppGrid, []byte("one-x"), []byte("two-x"))

	data, contentType, ok := Icon(m, IconAppGrid)
	require.True(t, ok)
	assert.Equal(t, []byte("two-x"), data)
	assert.Equal(t, "image/png", contentType)
}

func TestIconUnknownContext(t *testing.T) {
	m := newManifest(t)
	setSVGIcon(t, m, IconAppGrid, "<svg/>")

	_, _, ok := Icon(m, "../../etc/passwd")
	assert.False(t, ok, "icon contexts are a fixed allowlist, not paths")
}

func TestIconMissing(t *testing.T) {
	m := newManifest(t)
	_, _, ok := Icon(m, IconAppGrid)
	assert.False(t, ok, "a manifest with no icon has nothing to serve")

	// An empty SVG string is not a usable image either.
	empty := newManifest(t)
	setSVGIcon(t, empty, IconAppGrid, "")
	_, _, ok = Icon(empty, IconAppGrid)
	assert.False(t, ok)
}
