package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/logging"
)

const (
	// oauthHTTPTimeout bounds a provider round trip. A login that hangs
	// behind a stuck provider would otherwise hold the request forever.
	oauthHTTPTimeout = 10 * time.Second

	// maxOAuthResponseBody caps what a provider can make us buffer. Token
	// and profile responses are kilobytes; anything larger is a bug or an
	// attack.
	maxOAuthResponseBody = 1 << 20
)

var defaultOAuthClient = &http.Client{Timeout: oauthHTTPTimeout}

// A ProviderError is a callback failure. Message is safe to show the user
// (the failed-login page renders it); Cause carries the underlying detail for
// debug logs and is never shown. Errors returned by a Provider should be a
// *ProviderError or wrap one, so the handler can keep the page friendly.
type ProviderError struct {
	Message string
	Cause   error
}

func (e *ProviderError) Error() string { return e.Message }

func (e *ProviderError) Unwrap() error { return e.Cause }

func providerError(format string, args ...any) *ProviderError {
	return &ProviderError{Message: fmt.Sprintf(format, args...)}
}

// oauthLoginParams returns the authorization-code query parameters shared by
// the login providers. Provider-specific extras (prompt, access_type) are set
// by the caller.
func oauthLoginParams(clientID, redirectURL, scope string, st State) url.Values {
	return url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirectURL},
		"response_type":         {"code"},
		"scope":                 {scope},
		"state":                 {st.Value},
		"code_challenge":        {st.PKCEChallenge()},
		"code_challenge_method": {"S256"},
	}
}

// buildAuthURL appends params to authURL as its query string.
func buildAuthURL(authURL string, params url.Values) (string, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	u.RawQuery = params.Encode()
	return u.String(), nil
}

// tokenResponse is the subset of an OAuth token-endpoint response Tempest
// reads. Only one of AccessToken and IDToken is populated, depending on the
// provider.
type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	IDToken          string `json:"id_token"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// requestToken runs the authorization-code exchange common to all providers:
// it validates the callback state's code parameter, posts the PKCE form to
// tokenURL, and turns provider error responses into a *ProviderError.
func requestToken(
	r *http.Request,
	client *http.Client,
	tokenURL, clientID string,
	clientSecret logging.Secret,
	redirectURL string,
	st State,
) (tokenResponse, error) {
	var tok tokenResponse
	q := r.URL.Query()
	if err := callbackError(q); err != nil {
		return tok, err
	}
	code := q.Get("code")
	if code == "" {
		return tok, providerError("the login provider sent no authorization code")
	}

	body, err := postForm(r.Context(), client, tokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURL},
		"client_id":     {clientID},
		"client_secret": {clientSecret.Reveal()},
		"code_verifier": {st.PKCEVerifier},
	}, nil)
	if err != nil {
		return tok, err
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return tok, &ProviderError{Message: "could not read the login provider's response", Cause: err}
	}
	if tok.Error != "" {
		return tok, &ProviderError{
			Message: fmt.Sprintf("the login provider refused the code exchange (%s)", tok.Error),
			Cause:   fmt.Errorf("token endpoint: %s", tok.ErrorDescription),
		}
	}
	return tok, nil
}

// callbackError interprets the provider's ?error= parameters. A denied
// consent is a normal outcome, not a server problem: the user gets "login was
// cancelled" and the code goes to the debug log (R7).
func callbackError(q url.Values) error {
	code := q.Get("error")
	if code == "" {
		return nil
	}
	if code == "access_denied" {
		return providerError("login was cancelled")
	}
	// Do not echo error_description: it is the provider's text, not ours,
	// and has no business on a public page. The code identifies the case.
	return providerError("the login provider refused the request (%s)", code)
}

// postForm posts form to u and returns the response body. A non-200 response
// is an error; the body is kept (truncated) as the cause for the debug log.
func postForm(
	ctx context.Context,
	client *http.Client,
	u string,
	form url.Values,
	headers map[string]string,
) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &ProviderError{Message: "could not build the login request", Cause: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return doRequest(client, req)
}

// getJSON fetches u with the given bearer token and decodes the response into
// out.
func getJSON(
	ctx context.Context,
	client *http.Client,
	u, bearer string,
	headers map[string]string,
	out any,
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return &ProviderError{Message: "could not build the profile request", Cause: err}
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	body, err := doRequest(client, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &ProviderError{Message: "could not read the login provider's response", Cause: err}
	}
	return nil
}

func doRequest(client *http.Client, req *http.Request) ([]byte, error) {
	if client == nil {
		client = defaultOAuthClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &ProviderError{Message: "could not reach the login provider", Cause: err}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthResponseBody))
	if err != nil {
		return nil, &ProviderError{Message: "could not read the login provider's response", Cause: err}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &ProviderError{
			Message: fmt.Sprintf("the login provider rejected the request (HTTP %d)", resp.StatusCode),
			Cause:   fmt.Errorf("response body: %s", truncateBody(body)),
		}
	}
	return body, nil
}

func truncateBody(body []byte) string {
	const limit = 512
	if len(body) > limit {
		return string(body[:limit]) + "..."
	}
	return string(body)
}

// displayNameOr returns name, falling back to the local part of email and
// then to fallback. Providers always return a non-empty display name so a
// new account is never created with a blank profile.
func displayNameOr(name, email, fallback string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	if email != "" {
		return email
	}
	return fallback
}
