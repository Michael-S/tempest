package tls

import (
	"context"
	stdtls "crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zenhack.net/go/tempest/internal/common/atomicfile"
)

const (
	// DefaultRenewBefore is the remaining-validity threshold below which
	// Ensure requests a new certificate (R2: >30 days remaining means load
	// the stored cert and do not renew).
	DefaultRenewBefore = 30 * 24 * time.Hour
	// DefaultRenewInterval is how often Run calls Ensure (R2: every 12h).
	DefaultRenewInterval = 12 * time.Hour
	// DefaultMaxOrdersPerDay is the ACME order limit (R8).
	DefaultMaxOrdersPerDay = 5
	// DefaultOrderWindow is the window the order limit counts over (R8).
	DefaultOrderWindow = 24 * time.Hour
)

var (
	// ErrNoCertificate is returned by GetCertificate before any certificate
	// has been loaded or obtained.
	ErrNoCertificate = errors.New("tls: no certificate available yet")
	// ErrRateLimited is returned by Ensure when the persisted ACME order
	// limit has been reached.
	ErrRateLimited = errors.New("tls: ACME order rate limit reached")
	// ErrNoObtainer is returned by Ensure when no Obtain function is set.
	ErrNoObtainer = errors.New("tls: no certificate obtainer configured")
)

// Obtainer requests a certificate for domains and returns the PEM-encoded
// certificate chain and private key. Tests substitute a fake; production uses
// acme.Config.Obtain.
type Obtainer func(ctx context.Context, domains []string) (certPEM, keyPEM []byte, err error)

// Options configures a Manager. The zero value of the tuning fields uses the
// documented defaults.
type Options struct {
	// StoreDir is this root domain's certificate store (see StoreDir).
	StoreDir string
	// Domains are the names the served certificate must cover, e.g.
	// ["example.com", "*.example.com"].
	Domains []string
	// Obtain acquires a new certificate. Nil disables renewal.
	Obtain Obtainer
	// AttemptsPath is where ACME order attempts are persisted (R8). When
	// empty, attempts are counted in memory only.
	AttemptsPath string
	Logger       *slog.Logger
	Now          func() time.Time

	RenewBefore     time.Duration
	RenewInterval   time.Duration
	MaxOrdersPerDay int
	OrderWindow     time.Duration
}

// Manager owns one root domain's certificate: it serves the current
// certificate from an atomic pointer, so a renewal replaces it without
// rebuilding listeners or restarting (R3).
type Manager struct {
	opts Options
	log  *slog.Logger

	mu       sync.Mutex
	attempts []time.Time
	cur      atomic.Pointer[stdtls.Certificate]
}

// NewManager builds a Manager and loads an existing, unexpired certificate
// from the store synchronously, so startup serves it immediately. It never
// contacts the ACME server; call Ensure or Run for that.
func NewManager(opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.RenewBefore == 0 {
		opts.RenewBefore = DefaultRenewBefore
	}
	if opts.RenewInterval == 0 {
		opts.RenewInterval = DefaultRenewInterval
	}
	if opts.MaxOrdersPerDay == 0 {
		opts.MaxOrdersPerDay = DefaultMaxOrdersPerDay
	}
	if opts.OrderWindow == 0 {
		opts.OrderWindow = DefaultOrderWindow
	}
	m := &Manager{opts: opts, log: opts.Logger}
	if opts.StoreDir != "" {
		pair, _, err := Load(opts.StoreDir)
		switch {
		case err == nil:
			if opts.Now().Before(pair.Leaf.NotAfter) {
				m.cur.Store(pair)
			} else {
				m.log.Warn("stored TLS certificate has expired; a new one is needed",
					"not-after", pair.Leaf.NotAfter.UTC())
			}
		case errors.Is(err, fs.ErrNotExist):
			// No stored certificate yet.
		default:
			m.log.Warn("ignoring unreadable TLS certificate store",
				"dir", opts.StoreDir, "error", err)
		}
	}
	return m
}

// Current returns the certificate being served, or nil if none is available.
func (m *Manager) Current() *stdtls.Certificate {
	return m.cur.Load()
}

// GetCertificate implements tls.Config.GetCertificate (R3). It reads the
// atomic pointer, so it is safe to call concurrently with Ensure.
func (m *Manager) GetCertificate(*stdtls.ClientHelloInfo) (*stdtls.Certificate, error) {
	cur := m.cur.Load()
	if cur == nil {
		return nil, ErrNoCertificate
	}
	return cur, nil
}

// TLSConfig returns the shared HTTPS configuration wired to this manager.
func (m *Manager) TLSConfig() *stdtls.Config {
	return &stdtls.Config{
		MinVersion:     stdtls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
		GetCertificate: m.GetCertificate,
	}
}

// Ensure makes sure a usable certificate is loaded: a stored certificate with
// more than RenewBefore remaining (and covering Domains) is kept without
// contacting ACME; otherwise a new one is obtained, written to the store, and
// installed. On failure the existing certificate (if any) stays in place and
// the error is returned (R5).
func (m *Manager) Ensure(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.opts.Now()
	if cur := m.cur.Load(); cur != nil && cur.Leaf != nil {
		if now.Before(cur.Leaf.NotAfter.Add(-m.opts.RenewBefore)) &&
			coversDomains(cur.Leaf, m.opts.Domains) {
			return nil
		}
	}
	if m.opts.Obtain == nil {
		return ErrNoObtainer
	}
	if m.opts.StoreDir == "" {
		return errors.New("tls: no certificate store directory configured")
	}
	// Count the attempt before contacting ACME: failed orders consume the
	// server's rate-limit budget too (R8).
	if err := m.reserveAttempt(now); err != nil {
		return err
	}
	certPEM, keyPEM, err := m.opts.Obtain(ctx, m.opts.Domains)
	if err != nil {
		return err
	}
	pair, err := stdtls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("tls: obtained an invalid certificate/key pair: %w", err)
	}
	leaf, err := parseLeaf(&pair)
	if err != nil {
		return err
	}
	if !now.Before(leaf.NotAfter) {
		return fmt.Errorf("tls: obtained certificate is already expired (not-after %s)", leaf.NotAfter.UTC())
	}
	if _, err := WriteCert(m.opts.StoreDir, certPEM, keyPEM); err != nil {
		return err
	}
	m.cur.Store(&pair)
	m.log.Info("installed TLS certificate",
		"domains", m.opts.Domains,
		"not-after", leaf.NotAfter.UTC(),
		"issuer", leaf.Issuer.CommonName,
	)
	return nil
}

// Run calls Ensure immediately and then every RenewInterval until ctx is
// cancelled. It logs failures instead of returning them, and never stops
// serving the existing certificate because a renewal failed (R5). The first
// Ensure runs in the caller's goroutine, which main starts with `go`, so
// startup is not blocked (Pitfalls).
func (m *Manager) Run(ctx context.Context) {
	m.runOnce(ctx)
	ticker := time.NewTicker(m.opts.RenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.runOnce(ctx)
		}
	}
}

func (m *Manager) runOnce(ctx context.Context) {
	if err := m.Ensure(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		if m.Current() == nil {
			m.log.Error("ACME certificate unavailable; serving HTTP only until a certificate can be obtained",
				"error", err)
		} else {
			m.log.Error("ACME certificate renewal failed; keeping the existing certificate",
				"error", err)
		}
	}
}

// reserveAttempt records one ACME order attempt in the persisted log and
// refuses when MaxOrdersPerDay attempts already fall inside OrderWindow (R8).
func (m *Manager) reserveAttempt(now time.Time) error {
	cutoff := now.Add(-m.opts.OrderWindow)
	var attempts []time.Time
	if m.opts.AttemptsPath != "" {
		data, err := os.ReadFile(m.opts.AttemptsPath)
		switch {
		case err == nil:
			if err := json.Unmarshal(data, &attempts); err != nil {
				return fmt.Errorf("tls: parsing %s: %w", m.opts.AttemptsPath, err)
			}
		case errors.Is(err, fs.ErrNotExist):
			// No attempts recorded yet.
		default:
			return fmt.Errorf("tls: reading %s: %w", m.opts.AttemptsPath, err)
		}
	} else {
		attempts = m.attempts
	}

	recent := make([]time.Time, 0, len(attempts)+1)
	for _, at := range attempts {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	if len(recent) >= m.opts.MaxOrdersPerDay {
		return fmt.Errorf("%w: %d attempts in the last %s (limit %d)",
			ErrRateLimited, len(recent), m.opts.OrderWindow, m.opts.MaxOrdersPerDay)
	}
	m.attempts = append(recent, now)
	if m.opts.AttemptsPath != "" {
		data, err := json.MarshalIndent(m.attempts, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicfile.WriteFile(m.opts.AttemptsPath, append(data, '\n'), 0600); err != nil {
			return fmt.Errorf("tls: persisting ACME attempts: %w", err)
		}
	}
	return nil
}

// coversDomains reports whether leaf covers every name in domains. Wildcard
// entries ("*.example.com") must match a SAN pattern exactly; ordinary host
// names and IP literals are matched with x509's wildcard rules.
func coversDomains(leaf *x509.Certificate, domains []string) bool {
	for _, want := range domains {
		if want == "" {
			continue
		}
		if strings.HasPrefix(want, "*.") {
			found := false
			for _, san := range leaf.DNSNames {
				if san == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			continue
		}
		if err := leaf.VerifyHostname(want); err != nil {
			return false
		}
	}
	return true
}
