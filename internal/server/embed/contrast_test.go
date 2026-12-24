package embed

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestContrastRatios is the M7-03b R4 gate: it parses the theme variables out
// of style.css, resolves var() indirection for the light and dark profiles,
// and asserts the WCAG contrast ratio of every text/background pairing the
// shell actually renders. A palette edit that drops text below 4.5:1 fails
// here instead of needing a manual audit.
func TestContrastRatios(t *testing.T) {
	css, err := os.ReadFile("style.css")
	if err != nil {
		t.Fatalf("reading style.css: %v", err)
	}
	light, dark, err := parseThemes(string(css))
	if err != nil {
		t.Fatalf("parsing style.css themes: %v", err)
	}

	pairs := []struct {
		fg, bg string
	}{
		{"default-content-color", "default-content-bgcolor"},
		{"sidebar-color", "sidebar-bgcolor"},
		{"sidebar-color", "sidebar-bgcolor-inactive-tab"},
		{"sidebar-color-active", "sidebar-bgcolor-active-tab"},
		{"muted-color", "default-content-bgcolor"},
		{"muted-color", "modal-content-bgcolor"},
		{"muted-color", "sidebar-bgcolor"},
		{"default-content-color", "modal-content-bgcolor"},
		{"error-color", "error-bgcolor"},
		{"warning-color", "warning-bgcolor"},
		{"success-color", "success-bgcolor"},
		{"accent-color", "default-content-bgcolor"},
		{"accent-color", "sidebar-bgcolor"},
		{"accent-color", "sidebar-bgcolor-active-tab"},
		{"sidebar-color", "sidebar-hover-bgcolor"},
		{"nav-active-color", "nav-active-bgcolor"},
		{"button-color", "button-bgcolor"},
		{"button-color", "button-hover-bgcolor"},
		{"default-content-color", "input-bgcolor"},
		{"default-content-color", "card-bgcolor"},
		{"muted-color", "card-bgcolor"},
		{"muted-color", "input-bgcolor"},
	}
	themes := []struct {
		name string
		vars map[string]string
	}{
		{"light", light},
		{"dark", dark},
	}
	for _, theme := range themes {
		for _, p := range pairs {
			fg, err := resolveColor(theme.vars, p.fg)
			if err != nil {
				t.Fatalf("%s: %s: %v", theme.name, p.fg, err)
			}
			bg, err := resolveColor(theme.vars, p.bg)
			if err != nil {
				t.Fatalf("%s: %s: %v", theme.name, p.bg, err)
			}
			ratio := contrastRatio(fg, bg)
			if ratio < 4.5 {
				t.Errorf("%s: %s on %s has contrast %.2f:1, want >= 4.5:1", theme.name, p.fg, p.bg, ratio)
			}
		}
	}
}

// TestNonTextContrastRatios is the M16-05 WCAG 1.4.11 gate: control
// boundaries (input/button borders) and the focus ring need 3:1 non-text
// contrast against the surfaces they delineate in both themes.
func TestNonTextContrastRatios(t *testing.T) {
	css, err := os.ReadFile("style.css")
	if err != nil {
		t.Fatalf("reading style.css: %v", err)
	}
	light, dark, err := parseThemes(string(css))
	if err != nil {
		t.Fatalf("parsing style.css themes: %v", err)
	}
	pairs := []struct {
		fg, bg string
	}{
		{"input-border-color", "input-bgcolor"},
		{"input-border-color", "default-content-bgcolor"},
		{"input-border-color", "card-bgcolor"},
		{"input-border-color", "modal-content-bgcolor"},
		{"button-border-color", "button-bgcolor"},
		{"button-border-color", "button-hover-bgcolor"},
		{"button-border-color", "default-content-bgcolor"},
		{"button-border-color", "card-bgcolor"},
		{"focus-color", "default-content-bgcolor"},
		{"focus-color", "card-bgcolor"},
		{"focus-color", "button-bgcolor"},
		{"focus-color", "sidebar-bgcolor"},
		{"focus-color", "modal-content-bgcolor"},
	}
	themes := []struct {
		name string
		vars map[string]string
	}{
		{"light", light},
		{"dark", dark},
	}
	for _, theme := range themes {
		for _, p := range pairs {
			fg, err := resolveColor(theme.vars, p.fg)
			if err != nil {
				t.Fatalf("%s: %s: %v", theme.name, p.fg, err)
			}
			bg, err := resolveColor(theme.vars, p.bg)
			if err != nil {
				t.Fatalf("%s: %s: %v", theme.name, p.bg, err)
			}
			if ratio := contrastRatio(fg, bg); ratio < 3.0 {
				t.Errorf("%s: %s on %s has contrast %.2f:1, want >= 3.0:1",
					theme.name, p.fg, p.bg, ratio)
			}
		}
	}
}

var (
	commentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)
	rootRe    = regexp.MustCompile(`(?s):root\s*\{([^}]*)\}`)
	declRe    = regexp.MustCompile(`--([a-z0-9-]+)\s*:\s*([^;]+);`)
	varRe     = regexp.MustCompile(`var\(\s*--([a-z0-9-]+)\s*\)`)
)

func parseThemes(css string) (light, dark map[string]string, err error) {
	css = commentRe.ReplaceAllString(css, "")
	darkStart := strings.Index(css, "prefers-color-scheme: dark")
	if darkStart < 0 {
		return nil, nil, fmt.Errorf("no dark theme block")
	}
	light = map[string]string{}
	dark = map[string]string{}
	found := 0
	for _, m := range rootRe.FindAllStringSubmatchIndex(css, -1) {
		body := css[m[2]:m[3]]
		target := light
		if m[0] > darkStart {
			target = dark
		}
		for _, decl := range declRe.FindAllStringSubmatch(body, -1) {
			target[decl[1]] = strings.TrimSpace(decl[2])
		}
		found++
	}
	if found < 2 {
		return nil, nil, fmt.Errorf("expected light and dark :root blocks, found %d", found)
	}
	// Dark overrides only the profile variables; everything else inherits the
	// palette from the light block.
	for k, v := range light {
		if _, ok := dark[k]; !ok {
			dark[k] = v
		}
	}
	return light, dark, nil
}

func resolveColor(vars map[string]string, name string) (rgb, error) {
	value, ok := vars[name]
	if !ok {
		return rgb{}, fmt.Errorf("undefined variable --%s", name)
	}
	for depth := 0; depth < 16; depth++ {
		m := varRe.FindStringSubmatch(value)
		if m == nil {
			return parseColor(value)
		}
		next, ok := vars[m[1]]
		if !ok {
			return rgb{}, fmt.Errorf("undefined variable --%s", m[1])
		}
		value = next
	}
	return rgb{}, fmt.Errorf("var() cycle resolving --%s", name)
}

type rgb struct{ r, g, b uint8 }

func parseColor(s string) (rgb, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if strings.HasPrefix(s, "#") {
		h := s[1:]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		if len(h) != 6 {
			return rgb{}, fmt.Errorf("unsupported hex colour %q", s)
		}
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			return rgb{}, fmt.Errorf("bad hex colour %q: %w", s, err)
		}
		return rgb{uint8(v >> 16), uint8(v >> 8), uint8(v)}, nil
	}
	open := strings.IndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if open < 0 || closeIdx < open {
		return rgb{}, fmt.Errorf("unsupported colour %q", s)
	}
	fn := strings.TrimSpace(s[:open])
	body := s[open+1 : closeIdx]
	body = strings.ReplaceAll(body, "/", " ")
	body = strings.ReplaceAll(body, ",", " ")
	fields := strings.Fields(body)
	if len(fields) < 3 {
		return rgb{}, fmt.Errorf("malformed colour %q", s)
	}
	switch fn {
	case "hsl", "hsla":
		h, err := strconv.ParseFloat(strings.TrimSuffix(fields[0], "deg"), 64)
		if err != nil {
			return rgb{}, fmt.Errorf("bad hue in %q", s)
		}
		sat, err := strconv.ParseFloat(strings.TrimSuffix(fields[1], "%"), 64)
		if err != nil {
			return rgb{}, fmt.Errorf("bad saturation in %q", s)
		}
		lum, err := strconv.ParseFloat(strings.TrimSuffix(fields[2], "%"), 64)
		if err != nil {
			return rgb{}, fmt.Errorf("bad lightness in %q", s)
		}
		r, g, b := hslToRGB(h, sat/100, lum/100)
		return rgb{r, g, b}, nil
	case "rgb", "rgba":
		vals := make([]uint8, 3)
		for i := 0; i < 3; i++ {
			v, err := strconv.ParseFloat(strings.TrimSuffix(fields[i], "%"), 64)
			if err != nil {
				return rgb{}, fmt.Errorf("bad channel in %q", s)
			}
			if strings.HasSuffix(fields[i], "%") {
				v = v * 255 / 100
			}
			vals[i] = uint8(math.Round(v))
		}
		return rgb{vals[0], vals[1], vals[2]}, nil
	default:
		return rgb{}, fmt.Errorf("unsupported colour function %q", fn)
	}
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	h = math.Mod(math.Mod(h, 360)+360, 360)
	c := (1 - math.Abs(2*l-1)) * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := l - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g, b = c, x, 0
	case h < 120:
		r, g, b = x, c, 0
	case h < 180:
		r, g, b = 0, c, x
	case h < 240:
		r, g, b = 0, x, c
	case h < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	return uint8(math.Round((r + m) * 255)), uint8(math.Round((g + m) * 255)), uint8(math.Round((b + m) * 255))
}

func contrastRatio(a, b rgb) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	hi, lo := math.Max(la, lb), math.Min(la, lb)
	return (hi + 0.05) / (lo + 0.05)
}

func relativeLuminance(c rgb) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
}
