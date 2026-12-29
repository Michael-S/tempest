// Package update implements the release manifest, its Ed25519 signature
// verification, and the semver comparison behind `tempest check-update`
// (M5-05a). M5-05b adds the applying half in apply.go: download, extraction
// with per-file hash checks, the pre-update backup, the atomic versioned
// directory swap, the health check, rollback and pruning. Check-only paths
// never write to disk.
package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

const (
	// ChannelStable and ChannelBeta are the only release channels.
	ChannelStable = "stable"
	ChannelBeta   = "beta"
	// DefaultChannel is the channel used when none is requested.
	DefaultChannel = ChannelStable

	// envReleaseKey overrides the build-time pinned public key for private
	// deployments (M5-05a R1).
	envReleaseKey = "TEMPEST_RELEASE_KEY"
	// envManifestURL supplies the release manifest URL when --manifest-url is
	// not given.
	envManifestURL = "TEMPEST_MANIFEST_URL"
	// envUpdateChannel selects the release channel (M17-26) when --channel is
	// not given.
	envUpdateChannel = "TEMPEST_UPDATE_CHANNEL"
	// envTrustedKeys is the comma-separated allowlist of trusted release-key
	// fingerprints (M17-26).
	envTrustedKeys = "TEMPEST_TRUSTED_KEYS"
	// channelPlaceholder is replaced with the requested channel in a resolved
	// manifest URL, if present.
	channelPlaceholder = "{channel}"

	maxManifestBytes  = 1 << 20
	maxSignatureBytes = 4096
	fetchTimeout      = 30 * time.Second
)

// Build-time pins, set by internal/make with
//
//	-ldflags "-X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=... \
//	          -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=... \
//	          -X zenhack.net/go/tempest/internal/server/update.pinnedDefaultChannel=... \
//	          -X zenhack.net/go/tempest/internal/server/update.pinnedTrustedKeys=..."
//
// All start empty: there is no pinned release key, default release host,
// default channel or trusted-key allowlist yet (see M5-05a/M17-26
// Implementation notes).
var (
	pinnedReleaseKey     string
	pinnedManifestURL    string
	pinnedDefaultChannel string
	pinnedTrustedKeys    string
)

var (
	// ErrBadSignature means the manifest bytes did not verify under the key.
	ErrBadSignature = errors.New("manifest signature verification failed")
	// ErrNoSignature means neither a sibling .sig nor an inline signature
	// field was found.
	ErrNoSignature = errors.New("manifest is not signed: no sibling .sig and no inline \"signature\" field")
	// ErrNoManifestURL means no manifest URL was passed, in the environment,
	// or pinned at build time.
	ErrNoManifestURL = errors.New("no release manifest URL configured: pass --manifest-url, set " + envManifestURL + ", or build with a pinned default")
)

// ValidateChannel reports whether channel is one of the release channels.
func ValidateChannel(channel string) error {
	switch channel {
	case ChannelStable, ChannelBeta:
		return nil
	}
	return fmt.Errorf("unknown channel %q (want %q or %q)", channel, ChannelStable, ChannelBeta)
}

// Manifest is the signed release metadata (M5-05a R1). The signature itself is
// not part of the struct: it is a detached sibling (.sig) or an appended inline
// "signature" member, and verification is over the exact manifest bytes.
type Manifest struct {
	Version        string `json:"version"`
	Channel        string `json:"channel"`
	MinFromVersion string `json:"minFromVersion"`
	URL            string `json:"url"`
	SHA256         string `json:"sha256"`
	NotesURL       string `json:"notesUrl"`
	PublishedAt    string `json:"publishedAt"`
	// Files maps each archive-relative path (slash-separated, no leading
	// slash or ".." component) to the hex SHA-256 of its contents (M5-05b
	// R2). The manifest carries no per-file hashes before this field, so an
	// applying updater verifies the binaries against this map after
	// extracting them.
	Files map[string]string `json:"files"`
}

// Validate checks that the manifest carries a usable version, channel,
// minimum source version (when set), download URL and SHA-256 digest. A
// manifest that fails validation is refused like a bad signature: it is a hard
// error, never a warning.
func (m Manifest) Validate() error {
	if m.Version == "" {
		return errors.New("missing version")
	}
	if _, err := ParseVersion(m.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if err := ValidateChannel(m.Channel); err != nil {
		return fmt.Errorf("channel: %w", err)
	}
	if m.MinFromVersion != "" {
		if _, err := ParseVersion(m.MinFromVersion); err != nil {
			return fmt.Errorf("minFromVersion: %w", err)
		}
	}
	if m.URL == "" {
		return errors.New("missing url")
	}
	if !isSHA256Hex(m.SHA256) {
		return errors.New("sha256 must be 64 hex digits")
	}
	if len(m.Files) == 0 {
		return errors.New("missing files: the manifest must list the archive's file hashes")
	}
	for name, digest := range m.Files {
		if !validArchivePath(name) {
			return fmt.Errorf("files: invalid archive path %q (want a clean relative slash path)", name)
		}
		if !isSHA256Hex(digest) {
			return fmt.Errorf("files: %s: sha256 must be 64 hex digits", name)
		}
	}
	return nil
}

// validArchivePath reports whether name is a clean relative slash-separated
// path that cannot escape the extraction directory: no leading slash, no
// backslash, no "." or ".." components, and no empty component.
func validArchivePath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// KeyFingerprint returns the SHA-256 of the raw 32-byte Ed25519 public key as
// lowercase hex. It is the identifier the trusted-key allowlist uses
// (M17-26).
func KeyFingerprint(key ed25519.PublicKey) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// TrustedKeyFingerprints parses the trusted-key allowlist from
// TEMPEST_TRUSTED_KEYS and the build-time pinned list. Each entry is a 64-hex
// SHA-256 fingerprint of the raw Ed25519 public key, optionally prefixed with
// "sha256:". An invalid entry is an error (fail closed). An empty result means
// no allowlist is configured.
func TrustedKeyFingerprints() ([]string, error) {
	var out []string
	seen := map[string]bool{}
	raw := strings.TrimSpace(os.Getenv(envTrustedKeys))
	if raw == "" {
		raw = strings.TrimSpace(pinnedTrustedKeys)
	} else if pinned := strings.TrimSpace(pinnedTrustedKeys); pinned != "" {
		raw = raw + "," + pinned
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(entry), "sha256:") {
			entry = entry[len("sha256:"):]
		}
		entry = strings.ToLower(strings.TrimSpace(entry))
		if !isSHA256Hex(entry) {
			return nil, fmt.Errorf("%s: invalid trusted key fingerprint %q (want 64 hex digits, optional sha256: prefix)", envTrustedKeys, entry)
		}
		if !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	return out, nil
}

// ReleaseKey resolves the Ed25519 release public key: TEMPEST_RELEASE_KEY
// (hex or base64) overrides the key pinned at build time. An error is returned
// when neither is configured, rather than falling back to an unverified
// manifest. When a trusted-key allowlist is configured (TEMPEST_TRUSTED_KEYS
// or the build-time pin), the resolved key must match one of its fingerprints
// or ReleaseKey fails closed (M17-26).
func ReleaseKey() (ed25519.PublicKey, error) {
	raw := strings.TrimSpace(os.Getenv(envReleaseKey))
	source := envReleaseKey
	if raw == "" {
		raw = strings.TrimSpace(pinnedReleaseKey)
		source = "build-time pinned release key"
	}
	if raw == "" {
		return nil, fmt.Errorf("no release signing key configured: set %s or build with a pinned key", envReleaseKey)
	}
	key, err := ParsePublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	allowed, err := TrustedKeyFingerprints()
	if err != nil {
		return nil, err
	}
	if len(allowed) > 0 {
		fp := KeyFingerprint(key)
		ok := false
		for _, want := range allowed {
			if fp == want {
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("%s: release key fingerprint sha256:%s is not in the trusted-key allowlist", source, fp)
		}
	}
	return key, nil
}

// ParsePublicKey parses a 32-byte Ed25519 public key encoded as hex or base64
// (standard or URL-safe, padded or raw).
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := decodeBase64Any(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, fmt.Errorf("release key must be a %d-byte Ed25519 public key in hex or base64", ed25519.PublicKeySize)
}

// ResolveChannel resolves the release channel (M17-26): an explicit flag wins
// over TEMPEST_UPDATE_CHANNEL, which wins over the stored/environment-file
// setting, which wins over the build-time pinned default, which wins over
// "stable". An unknown channel is an error.
func ResolveChannel(flagValue, settingValue string) (string, error) {
	candidates := []string{flagValue, os.Getenv(envUpdateChannel), settingValue, pinnedDefaultChannel, DefaultChannel}
	channel := ""
	for _, c := range candidates {
		if c = strings.TrimSpace(c); c != "" {
			channel = c
			break
		}
	}
	if err := ValidateChannel(channel); err != nil {
		return "", err
	}
	return channel, nil
}

// ResolveManifestURL resolves the manifest URL for channel: the --manifest-url
// flag value wins over TEMPEST_MANIFEST_URL, which wins over the build-time
// pinned default. A "{channel}" placeholder in the result is replaced with
// channel (so one pinned template can serve both channels).
func ResolveManifestURL(flagValue, channel string) (string, error) {
	return ResolveManifestURLSetting(flagValue, "", channel)
}

// ResolveManifestURLSetting is ResolveManifestURL with the stored/environment-
// file UPDATE_MANIFEST_URL setting (M17-26) between TEMPEST_MANIFEST_URL and
// the build-time pin.
func ResolveManifestURLSetting(flagValue, settingValue, channel string) (string, error) {
	if err := ValidateChannel(channel); err != nil {
		return "", err
	}
	u := strings.TrimSpace(flagValue)
	if u == "" {
		u = strings.TrimSpace(os.Getenv(envManifestURL))
	}
	if u == "" {
		u = strings.TrimSpace(settingValue)
	}
	if u == "" {
		u = strings.TrimSpace(pinnedManifestURL)
	}
	if u == "" {
		return "", ErrNoManifestURL
	}
	u = strings.ReplaceAll(u, channelPlaceholder, channel)
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("invalid release manifest URL %q: want an http(s) URL", u)
	}
	return u, nil
}

// FetchAndVerify downloads the manifest and its signature, verifies the
// signature over the exact fetched bytes, and parses and validates the
// manifest. The detached sibling `<url>.sig` is preferred; when it is absent
// (404), an inline "signature" member is used if present.
func FetchAndVerify(manifestURL string, key ed25519.PublicKey) (Manifest, error) {
	var m Manifest
	if len(key) != ed25519.PublicKeySize {
		return m, fmt.Errorf("release key must be %d bytes", ed25519.PublicKeySize)
	}
	body, err := fetch(manifestURL, maxManifestBytes)
	if err != nil {
		return m, fmt.Errorf("fetching manifest: %w", err)
	}
	sigBody, err := fetchAllowMissing(manifestURL+".sig", maxSignatureBytes)
	if err != nil {
		return m, fmt.Errorf("fetching detached signature: %w", err)
	}
	var signed, sig []byte
	if sigBody != nil {
		sig, err = decodeSignature(sigBody)
		if err != nil {
			return m, fmt.Errorf("detached signature: %w", err)
		}
		signed = body
	} else {
		var ok bool
		signed, sig, ok, err = splitInlineSignature(body)
		if err != nil {
			return m, err
		}
		if !ok {
			return m, ErrNoSignature
		}
	}
	if !ed25519.Verify(key, signed, sig) {
		return m, ErrBadSignature
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return Manifest{}, fmt.Errorf("parsing manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("invalid manifest: %w", err)
	}
	return m, nil
}

var httpClient = &http.Client{Timeout: fetchTimeout}

func fetch(u string, limit int64) ([]byte, error) {
	body, err := fetchMaybeMissing(u, limit, false)
	if body == nil && err == nil {
		err = fmt.Errorf("unexpected empty response from %s", u)
	}
	return body, err
}

func fetchAllowMissing(u string, limit int64) ([]byte, error) {
	return fetchMaybeMissing(u, limit, true)
}

func fetchMaybeMissing(u string, limit int64, allowMissing bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound && allowMissing {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}

// DecodeSignature decodes a 64-byte Ed25519 signature from its raw bytes, hex,
// or base64 (standard or URL-safe, padded or raw). It is exported so other
// signed JSON documents (the app index, M6-01a) use the same encoding rules
// as release manifests.
func DecodeSignature(b []byte) ([]byte, error) {
	return decodeSignature(b)
}

// decodeSignature decodes a 64-byte Ed25519 signature from its raw bytes, hex,
// or base64 (standard or URL-safe, padded or raw). Surrounding whitespace (a
// trailing newline in a .sig file) is ignored.
func decodeSignature(b []byte) ([]byte, error) {
	// A raw signature may begin or end with a byte that happens to be
	// whitespace; check the untouched length before trimming for files.
	if len(b) == ed25519.SignatureSize {
		return b, nil
	}
	b = bytes.TrimSpace(b)
	if len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if raw, err := hex.DecodeString(string(b)); err == nil && len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	if raw, err := decodeBase64Any(string(b)); err == nil && len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	return nil, fmt.Errorf("signature must be %d raw bytes, hex, or base64", ed25519.SignatureSize)
}

func decodeBase64Any(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64")
}

// SplitInlineSignature extracts an appended inline "signature" member from a
// signed JSON document. It is exported for the app index (M6-01a), which uses
// the same signing convention as release manifests: the signed bytes are the
// object up to the "signature" member (minus the separating comma) closed by
// "}", and the member must be last.
func SplitInlineSignature(body []byte) (signed, sig []byte, found bool, err error) {
	return splitInlineSignature(body)
}

// splitInlineSignature extracts an appended inline "signature" member from a
// manifest body. Per M5-05a R1 the signature is appended: the signed bytes are
// the body up to the "signature" member (minus the separating comma) closed by
// "}". The signature member must be the last one.
func splitInlineSignature(body []byte) (signed, sig []byte, found bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, false, fmt.Errorf("manifest is not valid JSON: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, nil, false, errors.New("manifest is not a JSON object")
	}
	pos := int(dec.InputOffset())
	sigKeyStart := -1
	var sigRaw json.RawMessage
	members := 0
	for dec.More() {
		keyStart := pos
		for keyStart < len(body) && (body[keyStart] == ' ' || body[keyStart] == '\t' ||
			body[keyStart] == '\r' || body[keyStart] == '\n' || body[keyStart] == ',') {
			keyStart++
		}
		keyTok, err := dec.Token()
		if err != nil {
			return nil, nil, false, fmt.Errorf("manifest is not valid JSON: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, false, errors.New("manifest is not a JSON object")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, nil, false, fmt.Errorf("manifest is not valid JSON: %w", err)
		}
		pos = int(dec.InputOffset())
		members++
		if key == "signature" {
			if sigKeyStart >= 0 {
				return nil, nil, false, errors.New("manifest has more than one \"signature\" member")
			}
			sigKeyStart = keyStart
			sigRaw = raw
		}
	}
	valueEnd := pos
	if _, err := dec.Token(); err != nil {
		return nil, nil, false, fmt.Errorf("manifest is not valid JSON: %w", err)
	}
	jsonEnd := int(dec.InputOffset())
	if len(bytes.TrimSpace(body[jsonEnd:])) != 0 {
		return nil, nil, false, errors.New("manifest has trailing data after the JSON object")
	}
	if sigKeyStart < 0 {
		return nil, nil, false, nil
	}
	if members < 2 {
		return nil, nil, false, errors.New("manifest has no members besides \"signature\"")
	}
	if !bytes.Equal(bytes.TrimSpace(body[valueEnd:jsonEnd]), []byte("}")) {
		return nil, nil, false, errors.New("\"signature\" must be the last member of the manifest")
	}
	prefix := bytes.TrimRight(body[:sigKeyStart], " \t\r\n")
	if len(prefix) == 0 || prefix[len(prefix)-1] != ',' {
		return nil, nil, false, errors.New("malformed inline \"signature\" member")
	}
	signed = make([]byte, 0, len(prefix))
	signed = append(signed, bytes.TrimRight(prefix[:len(prefix)-1], " \t\r\n")...)
	signed = append(signed, '}')
	var s string
	if err := json.Unmarshal(sigRaw, &s); err != nil {
		return nil, nil, false, errors.New("manifest \"signature\" must be a string")
	}
	sig, err = decodeSignature([]byte(s))
	if err != nil {
		return nil, nil, false, err
	}
	return signed, sig, true, nil
}

// GenerateKey returns a fresh Ed25519 key pair. It backs the
// `tempest-release-key keygen` helper for local testing and release tooling.
func GenerateKey() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// SignManifest returns the detached Ed25519 signature over the exact manifest
// bytes. The manifest must be serialized canonically by the producer before
// signing; verification is over the bytes as fetched.
func SignManifest(priv ed25519.PrivateKey, manifestBytes []byte) []byte {
	return ed25519.Sign(priv, manifestBytes)
}

// ParsePrivateKey parses an Ed25519 private key from its 32-byte seed or
// 64-byte private key form, hex or base64 encoded.
func ParsePrivateKey(s string) (ed25519.PrivateKey, error) {
	s = strings.TrimSpace(s)
	for _, candidate := range [][]byte{decodeHexOrNil(s), decodeBase64OrNil(s)} {
		switch len(candidate) {
		case ed25519.SeedSize:
			return ed25519.NewKeyFromSeed(candidate), nil
		case ed25519.PrivateKeySize:
			return ed25519.PrivateKey(candidate), nil
		}
	}
	return nil, fmt.Errorf("signing key must be a %d-byte seed or %d-byte private key in hex or base64", ed25519.SeedSize, ed25519.PrivateKeySize)
}

func decodeHexOrNil(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

func decodeBase64OrNil(s string) []byte {
	b, err := decodeBase64Any(s)
	if err != nil {
		return nil
	}
	return b
}
