// Package intl provides the translation catalog shared by the Tempest shell
// and the server-rendered pages.
//
// Catalogs live in locales/<locale>.json next to this file and are embedded
// at build time, so the wasm shell never fetches translations at runtime.
// Every catalog is a flat JSON object: keys are dotted identifiers such as
// "grains.empty" and values are either a string or an object with "one" and
// "other" plural forms:
//
//	{
//	  "common.loading": "Loading...",
//	  "grains.count": {"one": "{count} grain", "other": "{count} grains"}
//	}
package intl

import (
	"embed"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

//go:generate go run ./cmd/intlgen -root ../../..

// localeFS holds every shipped catalog. Adding a locale is dropping one JSON
// file into locales/; no Go code changes.
//
//go:embed locales/*.json
var localeFS embed.FS

// defaultLocale is the fallback catalog for any missing translation.
const defaultLocale = "en"

type message struct {
	text  string
	one   string
	other string
	// plural is true when the catalog value was an object with one/other
	// forms.
	plural bool
}

// A catalog maps flat dotted keys to their translated message.
type catalog map[string]message

var catalogs = loadCatalogs()

func loadCatalogs() map[string]catalog {
	out := make(map[string]catalog)
	entries, err := localeFS.ReadDir("locales")
	if err != nil {
		// The embed directive guarantees locales/ exists; a failure here is a
		// build mistake, not a runtime condition.
		panic("intl: reading embedded locales: " + err.Error())
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || path.Ext(name) != ".json" {
			continue
		}
		locale := strings.ToLower(strings.TrimSuffix(name, ".json"))
		data, err := localeFS.ReadFile(path.Join("locales", name))
		if err != nil {
			panic("intl: reading locale " + name + ": " + err.Error())
		}
		cat, err := parseCatalog(data)
		if err != nil {
			panic("intl: parsing locale " + name + ": " + err.Error())
		}
		out[locale] = cat
	}
	return out
}

func parseCatalog(data []byte) (catalog, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	cat := make(catalog, len(raw))
	for key, value := range raw {
		msg, err := parseMessage(value)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
		cat[key] = msg
	}
	return cat, nil
}

func parseMessage(data json.RawMessage) (message, error) {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		return message{text: text}, nil
	}
	var forms struct {
		One   string `json:"one"`
		Other string `json:"other"`
	}
	if err := json.Unmarshal(data, &forms); err != nil {
		return message{}, err
	}
	if forms.One == "" && forms.Other == "" {
		return message{}, fmt.Errorf("plural message needs one and/or other")
	}
	return message{one: forms.One, other: forms.Other, plural: true}, nil
}

// AvailableLocales returns the shipped locale tags, sorted.
func AvailableLocales() []string {
	out := make([]string, 0, len(catalogs))
	for locale := range catalogs {
		out = append(out, locale)
	}
	sort.Strings(out)
	return out
}

// Supported reports whether locale names a shipped catalog (after the same
// normalization ForLocale applies).
func Supported(locale string) bool {
	full, base := splitLocale(locale)
	if _, ok := catalogs[full]; ok {
		return true
	}
	_, ok := catalogs[base]
	return ok
}

// splitLocale normalizes a language tag and also returns its primary subtag,
// e.g. "pt-BR" -> ("pt-br", "pt").
func splitLocale(locale string) (full, base string) {
	locale = strings.ToLower(strings.TrimSpace(locale))
	locale = strings.ReplaceAll(locale, "_", "-")
	base = locale
	if i := strings.IndexByte(base, '-'); i >= 0 {
		base = base[:i]
	}
	return locale, base
}

// matchCatalog finds the catalog for locale, trying an exact tag then the
// primary language subtag.
func matchCatalog(locale string) (catalog, string, bool) {
	full, base := splitLocale(locale)
	if cat, ok := catalogs[full]; ok {
		return cat, full, true
	}
	if cat, ok := catalogs[base]; ok {
		return cat, base, true
	}
	return nil, "", false
}

// ForLocale returns an L10N for locale, falling back to English when the
// catalog is missing. The zero L10N behaves like an empty catalog: T returns
// the key.
func ForLocale(locale string) L10N {
	cat, matched, ok := matchCatalog(locale)
	if !ok {
		cat = catalogs[defaultLocale]
		matched = defaultLocale
	}
	return L10N{
		locale:   matched,
		messages: cat,
		fallback: catalogs[defaultLocale],
	}
}

// CatalogJSON returns the shipped catalog for locale serialized in the
// catalog's own JSON shape: string values for plain messages and
// {"one":...,"other":...} objects for plural messages (M12-03). matched is
// the locale tag actually used (an exact tag, a primary-subtag match, or "en"
// when the request falls back); ok is false when the requested tag matched no
// shipped catalog and the English fallback was used. Callers never learn a
// filesystem path.
func CatalogJSON(locale string) (matched string, data []byte, ok bool) {
	cat, matched, ok := matchCatalog(locale)
	if !ok {
		cat = catalogs[defaultLocale]
		matched = defaultLocale
	}
	out := make(map[string]any, len(cat))
	for key, msg := range cat {
		if msg.plural {
			forms := make(map[string]string, 2)
			if msg.one != "" {
				forms["one"] = msg.one
			}
			if msg.other != "" {
				forms["other"] = msg.other
			}
			out[key] = forms
		} else {
			out[key] = msg.text
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		return matched, nil, false
	}
	return matched, data, ok
}

// An L10N is a localization bound to one catalog. Pass it by value.
type L10N struct {
	locale   string
	messages catalog
	fallback catalog
}

// Locale returns the bound locale tag, or "en" for the zero value.
func (l L10N) Locale() string {
	if l.locale == "" {
		return defaultLocale
	}
	return l.locale
}

// lookup returns the message for key from the localized catalog, falling back
// to English. The second result is false when the key is absent everywhere.
func (l L10N) lookup(key string) (message, bool) {
	if l.messages != nil {
		if msg, ok := l.messages[key]; ok && (msg.text != "" || msg.one != "" || msg.other != "") {
			return msg, true
		}
	}
	if l.fallback != nil {
		if msg, ok := l.fallback[key]; ok {
			return msg, true
		}
	}
	return message{}, false
}

// T returns the translation for key in this localization.
//
// Placeholders in the message are written {0}, {1}, ... for positional
// arguments, or {name} for entries of a single map[string]any argument. When
// the first argument is numeric, {count} is bound to it as well and a plural
// message (one/other object in the catalog) selects "one" when count == 1 and
// "other" otherwise. A missing key returns the key itself.
func (l L10N) T(key string, args ...any) string {
	msg, ok := l.lookup(key)
	if !ok {
		return key
	}
	text := msg.text
	if msg.plural {
		form := msg.other
		if count, ok := countArg(args); ok && count == 1 {
			form = msg.one
		}
		if form == "" {
			form = msg.one
		}
		if form == "" {
			form = msg.other
		}
		text = form
	}
	if text == "" {
		return ""
	}
	return format(text, args...)
}

// countArg extracts the plural selector: the first positional argument when
// it is numeric, or the "count" entry of a single map argument.
func countArg(args []any) (int64, bool) {
	if len(args) == 1 {
		if m, ok := args[0].(map[string]any); ok {
			if v, ok := m["count"]; ok {
				return toInt64(v)
			}
			return 0, false
		}
		if m, ok := args[0].(map[string]string); ok {
			if v, ok := m["count"]; ok {
				n, err := strconv.ParseInt(v, 10, 64)
				return n, err == nil
			}
			return 0, false
		}
	}
	if len(args) == 0 {
		return 0, false
	}
	return toInt64(args[0])
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), true
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), true
	default:
		return 0, false
	}
}

func format(text string, args ...any) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(text, '{')
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		j := strings.IndexByte(text[i+1:], '}')
		if j < 0 {
			b.WriteString(text)
			return b.String()
		}
		j += i + 1
		b.WriteString(text[:i])
		name := text[i+1 : j]
		if value, ok := lookupArg(name, args); ok {
			b.WriteString(value)
		} else {
			b.WriteString(text[i : j+1])
		}
		text = text[j+1:]
	}
}

func lookupArg(name string, args []any) (string, bool) {
	if idx, err := strconv.Atoi(name); err == nil {
		if idx < 0 || idx >= len(args) {
			return "", false
		}
		return stringify(args[idx]), true
	}
	if len(args) == 1 {
		switch m := args[0].(type) {
		case map[string]any:
			if v, ok := m[name]; ok {
				return stringify(v), true
			}
		case map[string]string:
			if v, ok := m[name]; ok {
				return v, true
			}
		}
	}
	if name == "count" && len(args) > 0 {
		if _, ok := countArg(args); ok {
			return stringify(args[0]), true
		}
	}
	return "", false
}

func stringify(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(v)
	}
}

// Negotiate picks the best shipped locale for an Accept-Language header. It
// ranks tags by q-value (stable for ties), matches exact tags or primary
// subtags, treats q=0 as excluded, and falls back to "en".
func Negotiate(acceptLanguage string) string {
	type candidate struct {
		tag string
		q   float64
	}
	var cands []candidate
	for _, part := range strings.Split(acceptLanguage, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tag := part
		q := 1.0
		if semi := strings.IndexByte(part, ';'); semi >= 0 {
			tag = strings.TrimSpace(part[:semi])
			for _, param := range strings.Split(part[semi+1:], ";") {
				param = strings.TrimSpace(param)
				if strings.HasPrefix(param, "q=") {
					if parsed, err := strconv.ParseFloat(strings.TrimPrefix(param, "q="), 64); err == nil {
						q = parsed
					}
				}
			}
		}
		if tag == "" || q <= 0 {
			continue
		}
		cands = append(cands, candidate{tag: tag, q: q})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].q > cands[j].q })
	for _, c := range cands {
		if c.tag == "*" {
			continue
		}
		if _, matched, ok := matchCatalog(c.tag); ok {
			return matched
		}
	}
	return defaultLocale
}
