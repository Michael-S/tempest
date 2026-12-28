package main

import (
	"encoding/base64"
	"encoding/json"

	pkgcapnp "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

type localizedTextJSON struct {
	DefaultText string `json:"defaultText,omitempty"`
}

type authorJSON struct {
	ContactEmail   string `json:"contactEmail,omitempty"`
	UpstreamAuthor string `json:"upstreamAuthor,omitempty"`
	PgpSignature   any    `json:"pgpSignature,omitempty"`
}

type metadataJSON struct {
	Icons            map[string]any     `json:"icons"`
	Website          string             `json:"website,omitempty"`
	CodeURL          string             `json:"codeUrl,omitempty"`
	License          map[string]any     `json:"license,omitempty"`
	Categories       []string           `json:"categories"`
	Author           *authorJSON        `json:"author,omitempty"`
	PgpKeyring       any                `json:"pgpKeyring,omitempty"`
	Description      *localizedTextJSON `json:"description,omitempty"`
	ShortDescription *localizedTextJSON `json:"shortDescription,omitempty"`
	Screenshots      []any              `json:"screenshots"`
	ChangeLog        *localizedTextJSON `json:"changeLog,omitempty"`
}

type verifiedInfoJSON struct {
	AppID            string             `json:"appId"`
	PackageID        string             `json:"packageId"`
	Title            *localizedTextJSON `json:"title,omitempty"`
	Version          uint32             `json:"version"`
	MarketingVersion *localizedTextJSON `json:"marketingVersion,omitempty"`
	Metadata         *metadataJSON      `json:"metadata,omitempty"`
}

func localizedText(lt util.LocalizedText) *localizedTextJSON {
	if !lt.IsValid() {
		return nil
	}
	text, err := lt.DefaultText()
	if err != nil {
		text = ""
	}
	return &localizedTextJSON{DefaultText: text}
}

func dataJSON(data []byte) any {
	if len(data) > 256 {
		return map[string]any{"call": map[string]any{
			"function": "LargeDataBlob",
			"params":   []any{len(data)},
		}}
	}
	return map[string]any{"call": map[string]any{
		"function": "Base64",
		"params":   []any{base64.StdEncoding.EncodeToString(data)},
	}}
}

func metadataToJSON(m pkgcapnp.Metadata) (*metadataJSON, error) {
	out := &metadataJSON{
		Icons:       map[string]any{},
		Categories:  []string{},
		Screenshots: []any{},
	}
	if m.HasWebsite() {
		if v, err := m.Website(); err == nil {
			out.Website = v
		}
	}
	if m.HasCodeUrl() {
		if v, err := m.CodeUrl(); err == nil {
			out.CodeURL = v
		}
	}
	license := m.License()
	switch license.Which() {
	case pkgcapnp.Metadata_license_Which_none:
		out.License = map[string]any{"none": nil}
	case pkgcapnp.Metadata_license_Which_proprietary:
		if lt, err := license.Proprietary(); err == nil {
			out.License = map[string]any{"proprietary": localizedText(lt)}
		}
	case pkgcapnp.Metadata_license_Which_publicDomain:
		if lt, err := license.PublicDomain(); err == nil {
			out.License = map[string]any{"publicDomain": localizedText(lt)}
		}
	case pkgcapnp.Metadata_license_Which_openSource:
		out.License = map[string]any{"openSource": license.OpenSource()}
	}

	icons := m.Icons()
	addIcon := func(name string, icon pkgcapnp.Metadata_Icon) {
		switch icon.Which() {
		case pkgcapnp.Metadata_Icon_Which_svg:
			if v, err := icon.Svg(); err == nil {
				out.Icons[name] = map[string]any{"svg": v}
			}
		case pkgcapnp.Metadata_Icon_Which_png:
			png := icon.Png()
			entry := map[string]any{}
			if png.HasDpi1x() {
				if data, err := png.Dpi1x(); err == nil {
					entry["dpi1x"] = dataJSON(data)
				}
			}
			if png.HasDpi2x() {
				if data, err := png.Dpi2x(); err == nil {
					entry["dpi2x"] = dataJSON(data)
				}
			}
			out.Icons[name] = map[string]any{"png": entry}
		}
	}
	if icons.HasAppGrid() {
		if icon, err := icons.AppGrid(); err == nil {
			addIcon("appGrid", icon)
		}
	}
	if icons.HasGrain() {
		if icon, err := icons.Grain(); err == nil {
			addIcon("grain", icon)
		}
	}
	if icons.HasMarket() {
		if icon, err := icons.Market(); err == nil {
			addIcon("market", icon)
		}
	}
	if icons.HasMarketBig() {
		if icon, err := icons.MarketBig(); err == nil {
			addIcon("marketBig", icon)
		}
	}

	if m.HasCategories() {
		list, err := m.Categories()
		if err != nil {
			return nil, err
		}
		for i := 0; i < list.Len(); i++ {
			out.Categories = append(out.Categories, list.At(i).String())
		}
	}

	author := m.Author()
	aj := &authorJSON{}
	hasAuthor := false
	if author.HasContactEmail() {
		if v, err := author.ContactEmail(); err == nil {
			aj.ContactEmail = v
			hasAuthor = true
		}
	}
	if author.HasUpstreamAuthor() {
		if v, err := author.UpstreamAuthor(); err == nil {
			aj.UpstreamAuthor = v
			hasAuthor = true
		}
	}
	if author.HasPgpSignature() {
		if data, err := author.PgpSignature(); err == nil {
			aj.PgpSignature = dataJSON(data)
			hasAuthor = true
		}
	}
	if hasAuthor {
		out.Author = aj
	}
	if m.HasPgpKeyring() {
		if data, err := m.PgpKeyring(); err == nil {
			out.PgpKeyring = dataJSON(data)
		}
	}
	if m.HasDescription() {
		if lt, err := m.Description(); err == nil {
			out.Description = localizedText(lt)
		}
	}
	if m.HasShortDescription() {
		if lt, err := m.ShortDescription(); err == nil {
			out.ShortDescription = localizedText(lt)
		}
	}
	if m.HasChangeLog() {
		if lt, err := m.ChangeLog(); err == nil {
			out.ChangeLog = localizedText(lt)
		}
	}
	if m.HasScreenshots() {
		list, err := m.Screenshots()
		if err != nil {
			return nil, err
		}
		for i := 0; i < list.Len(); i++ {
			shot := list.At(i)
			entry := map[string]any{
				"width":  shot.Width(),
				"height": shot.Height(),
			}
			switch shot.Which() {
			case pkgcapnp.Metadata_Screenshot_Which_png:
				if data, err := shot.Png(); err == nil {
					entry["png"] = dataJSON(data)
				}
			case pkgcapnp.Metadata_Screenshot_Which_jpeg:
				if data, err := shot.Jpeg(); err == nil {
					entry["jpeg"] = dataJSON(data)
				}
			}
			out.Screenshots = append(out.Screenshots, entry)
		}
	}
	return out, nil
}

func renderVerifiedInfo(meta spk.ExtractedPackageMetadata) ([]byte, error) {
	info := verifiedInfoJSON{
		AppID:     meta.AppID.String(),
		PackageID: meta.Hash.ID(),
		Version:   meta.Manifest.AppVersion(),
	}
	if meta.Manifest.HasAppTitle() {
		if title, err := meta.Manifest.AppTitle(); err == nil {
			info.Title = localizedText(title)
		}
	}
	if meta.Manifest.HasAppMarketingVersion() {
		if mv, err := meta.Manifest.AppMarketingVersion(); err == nil {
			info.MarketingVersion = localizedText(mv)
		}
	}
	if meta.Manifest.HasMetadata() {
		md, err := meta.Manifest.Metadata()
		if err != nil {
			return nil, err
		}
		mj, err := metadataToJSON(md)
		if err != nil {
			return nil, err
		}
		info.Metadata = mj
	}
	return json.MarshalIndent(info, "", "  ")
}
