// Package acme supports obtaining TLS certificates via ACME/Let's Encrypt.
package acme

import (
	"context"
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/go-acme/lego/v4/certcrypto"
	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/challenge"
	"github.com/go-acme/lego/v4/lego"
	"github.com/go-acme/lego/v4/providers/dns"
	"github.com/go-acme/lego/v4/registration"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/util/exn"
)

var (
	ErrNoProvider = errors.New("no dns01 challenge provider set")
)

func ConfigFromSettings(src settings.Source) (*Config, error) {
	return exn.Try(func(throw exn.Thrower) *Config {
		providerName := src.GetString("ACME_DNS_PROVIDER")
		if providerName == "" {
			throw(ErrNoProvider)
		}
		// NOTE (M6-06): dns.NewDNSChallengeProviderByName reads the
		// provider-specific credentials (e.g. ACME_DNS_* provider variables)
		// from the process environment; lego has no API to inject them from
		// the settings layer. doc/configure.md documents that DNS provider
		// credentials must be in the process environment.
		provider, err := dns.NewDNSChallengeProviderByName(providerName)
		throw(err)
		return &Config{
			User: User{
				Email: src.GetString("ACME_EMAIL"),
				// Email is the only user field lego's User interface needs;
				// registration/key data is persisted separately below.
			},
			Directory: src.GetString("ACME_DIRECTORY_URL"),
			Provider:  provider,
		}
	})
}

type Config struct {
	User
	Directory string
	Provider  challenge.Provider
	// AccountKeyPath, when set, is where the ACME account's private key is
	// persisted (PEM, mode 0600). Reusing one account key across runs avoids
	// hitting ACME's new-account rate limits. Empty means an ephemeral key.
	AccountKeyPath string
	// RegistrationPath, when set, is where the account registration resource
	// returned by the ACME server is persisted as JSON. Empty means the
	// account is re-registered on each Obtain (newAccount with the same key
	// returns the existing account, but the extra round trip is avoidable).
	RegistrationPath string
}

func (c *Config) ToLego() *lego.Config {
	ret := lego.NewConfig(&c.User)
	ret.CADirURL = c.Directory
	return ret
}

func (c *Config) ToClient() (*lego.Client, error) {
	return c.toClient(context.Background())
}

// toClient builds the lego client and binds ctx to its HTTP transport, so a
// cancelled context aborts an ACME exchange in progress. lego v4 has no
// context-aware API of its own.
func (c *Config) toClient(ctx context.Context) (*lego.Client, error) {
	legoCfg := c.ToLego()
	if legoCfg.HTTPClient != nil && legoCfg.HTTPClient.Transport != nil {
		legoCfg.HTTPClient.Transport = &ctxRoundTripper{
			ctx:  ctx,
			base: legoCfg.HTTPClient.Transport,
		}
	}
	client, err := lego.NewClient(legoCfg)
	if err != nil {
		return nil, err
	}
	if c.Provider != nil {
		if err := client.Challenge.SetDNS01Provider(c.Provider); err != nil {
			return nil, err
		}
	}
	return client, nil
}

// ctxRoundTripper attaches a context to every outgoing ACME HTTP request.
type ctxRoundTripper struct {
	ctx  context.Context
	base http.RoundTripper
}

func (t *ctxRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.WithContext(t.ctx))
}

type User struct {
	Email        string
	Registration *registration.Resource
	key          crypto.PrivateKey
}

func (u *User) GetEmail() string {
	return u.Email
}

func (u *User) GetRegistration() *registration.Resource {
	return u.Registration
}

func (u *User) GetPrivateKey() crypto.PrivateKey {
	return u.key
}

// Obtain requests a certificate for domains over DNS-01 and returns the
// certificate chain and private key in PEM form (R2). It registers the ACME
// account on first use, reusing AccountKeyPath/RegistrationPath when set, and
// never contacts a directory other than c.Directory (tests point it at a fake
// ACME server).
func (c *Config) Obtain(ctx context.Context, domains []string) (certPEM, keyPEM []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if len(domains) == 0 {
		return nil, nil, errors.New("acme: no domains requested")
	}
	if err := c.ensureAccountKey(); err != nil {
		return nil, nil, fmt.Errorf("acme: loading the account key: %w", err)
	}
	if err := c.loadRegistration(); err != nil {
		return nil, nil, fmt.Errorf("acme: loading the account registration: %w", err)
	}
	client, err := c.toClient(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("acme: creating the client: %w", err)
	}
	if c.Registration == nil {
		reg, err := client.Registration.Register(registration.RegisterOptions{
			TermsOfServiceAgreed: true,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("acme: registering the account: %w", err)
		}
		c.Registration = reg
		if err := c.saveRegistration(); err != nil {
			return nil, nil, fmt.Errorf("acme: saving the account registration: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	res, err := client.Certificate.Obtain(certificate.ObtainRequest{
		Domains: domains,
		Bundle:  true,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("acme: obtaining the certificate: %w", err)
	}
	return res.Certificate, res.PrivateKey, nil
}

// ensureAccountKey loads c.key from AccountKeyPath, or generates and persists
// a new account key when none exists yet.
func (c *Config) ensureAccountKey() error {
	if c.key != nil {
		return nil
	}
	if c.AccountKeyPath != "" {
		data, err := os.ReadFile(c.AccountKeyPath)
		switch {
		case err == nil:
			key, perr := certcrypto.ParsePEMPrivateKey(data)
			if perr != nil {
				return fmt.Errorf("parsing %s: %w", c.AccountKeyPath, perr)
			}
			c.key = key
			return nil
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	key, err := certcrypto.GeneratePrivateKey(certcrypto.EC256)
	if err != nil {
		return err
	}
	if c.AccountKeyPath != "" {
		if err := writeFileAtomic(c.AccountKeyPath, certcrypto.PEMEncode(key), 0600); err != nil {
			return err
		}
	}
	c.key = key
	return nil
}

// loadRegistration reads RegistrationPath into c.Registration, if the file
// exists.
func (c *Config) loadRegistration() error {
	if c.Registration != nil || c.RegistrationPath == "" {
		return nil
	}
	data, err := os.ReadFile(c.RegistrationPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var reg registration.Resource
	if err := json.Unmarshal(data, &reg); err != nil {
		return fmt.Errorf("parsing %s: %w", c.RegistrationPath, err)
	}
	c.Registration = &reg
	return nil
}

func (c *Config) saveRegistration() error {
	if c.RegistrationPath == "" || c.Registration == nil {
		return nil
	}
	data, err := json.MarshalIndent(c.Registration, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(c.RegistrationPath, append(data, '\n'), 0600)
}

// writeFileAtomic writes data to path via a temporary file in the same
// directory and a rename, creating the parent directory with mode 0700.
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
