// tempest-dev-login is a manual-testing helper for a local Tempest
// database. It lists accounts with their roles and login credentials, and
// mints a login link or session cookie for a chosen account.
//
// It is built into _build/ by make and is intentionally not installed by
// make install: it bypasses the normal login flow (and session cookies let
// the holder act as the chosen account), so it is only for development and
// manual testing.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"capnproto.org/go/capnp/v3"

	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const emailLoginTokenLifetime = 10 * time.Minute

const usageText = `Usage: tempest-dev-login list
       tempest-dev-login token [-cookie] ACCOUNT

Commands:
  list     list accounts with their roles and login credentials
  token    mint a login link/token for ACCOUNT (account id, email, login
           credential name, display name, or handle)

Flags for token:
  -cookie  mint a session cookie instead of an email login link; by default
           an account with an email login credential gets a single-use
           /login/email/<token> link, and other accounts get a session cookie
`

type accountInfo struct {
	database.AccountSummary
	Credentials []types.Credential
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(stdout, usageText)
		return 0
	}
	if args[0] != "list" && args[0] != "token" {
		fmt.Fprintf(stderr, "tempest-dev-login: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usageText)
		return 2
	}

	db, err := database.Open()
	if err != nil {
		fmt.Fprintf(stderr, "tempest-dev-login: opening database: %v\n", err)
		return 1
	}
	defer func() { _ = db.Close() }()

	return runWithDB(args, stdout, stderr, db, time.Now())
}

// runWithDB is run() with an injected database and clock, so tests can use an
// in-memory database without touching the configured database path.
func runWithDB(
	args []string,
	stdout, stderr io.Writer,
	db database.DB,
	now time.Time,
) int {
	switch args[0] {
	case "list":
		if len(args) != 1 {
			fmt.Fprintf(stderr, "tempest-dev-login: list takes no arguments\n")
			fmt.Fprint(stderr, usageText)
			return 2
		}
		accounts, err := loadAccounts(db)
		if err != nil {
			fmt.Fprintf(stderr, "tempest-dev-login: listing accounts: %v\n", err)
			return 1
		}
		printAccounts(stdout, accounts)
		return 0
	case "token":
		return runToken(args[1:], stdout, stderr, db, now)
	default:
		// run() rejects unknown commands before opening the database; keep this
		// guard for direct callers.
		fmt.Fprintf(stderr, "tempest-dev-login: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usageText)
		return 2
	}
}

func runToken(
	args []string,
	stdout, stderr io.Writer,
	db database.DB,
	now time.Time,
) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	forceCookie := fs.Bool("cookie", false, "mint a session cookie instead of an email login link")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "tempest-dev-login: token requires exactly one ACCOUNT argument")
		fmt.Fprint(stderr, usageText)
		return 2
	}

	accounts, err := loadAccounts(db)
	if err != nil {
		fmt.Fprintf(stderr, "tempest-dev-login: loading accounts: %v\n", err)
		return 1
	}
	account, err := resolveAccount(accounts, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "tempest-dev-login: %v\n", err)
		return 1
	}
	if account.Disabled {
		fmt.Fprintf(stderr, "tempest-dev-login: account %s is disabled\n", account.ID)
		return 1
	}

	email, hasEmail := emailLoginCredential(account)
	if !*forceCookie && hasEmail {
		token, err := mintEmailLoginToken(db, email, now)
		if err != nil {
			fmt.Fprintf(stderr, "tempest-dev-login: minting email login token: %v\n", err)
			return 1
		}
		baseURL := settings.NewLayered(db).GetString("BASE_URL")
		fmt.Fprintf(stdout, "Account: %s (%s)\n", account.ID, account.Role)
		fmt.Fprintf(stdout, "Login link (single use, expires in %s):\n", emailLoginTokenLifetime)
		fmt.Fprintf(stdout, "  %s/login/email/%s\n", strings.TrimRight(baseURL, "/"), token)
		fmt.Fprintf(stdout, "Login token:\n  %s\n", token)
		return 0
	}

	cookie, credential, err := mintSessionCookie(db, account, now)
	if err != nil {
		fmt.Fprintf(stderr, "tempest-dev-login: minting session cookie: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Account: %s (%s)\n", account.ID, account.Role)
	if !hasEmail {
		fmt.Fprintln(stdout, "No email login credential; minted a session cookie instead.")
	} else if *forceCookie {
		fmt.Fprintln(stdout, "Minted a session cookie (-cookie).")
	}
	fmt.Fprintf(stdout, "Credential: %s:%s\n", credential.Type, credential.ScopedID)
	fmt.Fprintln(stdout, "Session cookie (valid until logout/session revocation):")
	fmt.Fprintf(stdout, "  %s=%s\n", (session.UserSession{}).CookieName(), cookie)
	return 0
}

func loadAccounts(db database.DB) ([]accountInfo, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	summaries, _, err := tx.ListAccounts("", 0, 0)
	if err != nil {
		return nil, err
	}
	ret := make([]accountInfo, 0, len(summaries))
	for _, summary := range summaries {
		creds, err := tx.LoginCredentials(summary.ID)
		if err != nil {
			return nil, err
		}
		ret = append(ret, accountInfo{
			AccountSummary: summary,
			Credentials:    creds,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return ret, nil
}

func resolveAccount(accounts []accountInfo, query string) (accountInfo, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return accountInfo{}, errors.New("empty account query")
	}
	for _, a := range accounts {
		if string(a.ID) == q {
			return a, nil
		}
	}

	// Next match exact login credential names (e.g. a dev login name), then
	// email addresses case-insensitively, then profile display names/handles.
	if a, ok, err := uniqueMatch(accounts, query, func(a accountInfo) bool {
		for _, c := range a.Credentials {
			if c.ScopedID == q {
				return true
			}
		}
		return false
	}); ok || err != nil {
		return a, err
	}
	if a, ok, err := uniqueMatch(accounts, query, func(a accountInfo) bool {
		if strings.EqualFold(string(a.ID), q) {
			return true
		}
		if a.Email != "" && strings.EqualFold(a.Email, q) {
			return true
		}
		for _, c := range a.Credentials {
			if c.Type == types.EmailCredential && strings.EqualFold(c.ScopedID, q) {
				return true
			}
		}
		return false
	}); ok || err != nil {
		return a, err
	}
	if a, ok, err := uniqueMatch(accounts, query, func(a accountInfo) bool {
		return (a.DisplayName != "" && strings.EqualFold(a.DisplayName, q)) ||
			(a.Handle != "" && strings.EqualFold(a.Handle, q))
	}); ok || err != nil {
		return a, err
	}
	return accountInfo{}, fmt.Errorf("no account matches %q", query)
}

func uniqueMatch(
	accounts []accountInfo,
	query string,
	match func(accountInfo) bool,
) (accountInfo, bool, error) {
	var matched []accountInfo
	for _, a := range accounts {
		if match(a) {
			matched = append(matched, a)
		}
	}
	switch len(matched) {
	case 0:
		return accountInfo{}, false, nil
	case 1:
		return matched[0], true, nil
	default:
		ids := make([]string, len(matched))
		for i, a := range matched {
			ids[i] = string(a.ID)
		}
		sort.Strings(ids)
		return accountInfo{}, false, fmt.Errorf(
			"%q matches multiple accounts (%s); use an account id",
			query, strings.Join(ids, ", "),
		)
	}
}

func emailLoginCredential(account accountInfo) (string, bool) {
	for _, c := range account.Credentials {
		if c.Type == types.EmailCredential && c.ScopedID != "" {
			return c.ScopedID, true
		}
	}
	return "", false
}

func printAccounts(w io.Writer, accounts []accountInfo) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tROLE\tSTATUS\tNAME\tHANDLE\tEMAIL\tLOGIN CREDENTIALS")
	for _, a := range accounts {
		status := "active"
		if a.Disabled {
			status = "disabled"
		}
		creds := make([]string, 0, len(a.Credentials))
		for _, c := range a.Credentials {
			creds = append(creds, string(c.Type)+":"+c.ScopedID)
		}
		credText := strings.Join(creds, ",")
		if credText == "" {
			credText = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			orDash(string(a.ID)),
			orDash(string(a.Role)),
			status,
			orDash(a.DisplayName),
			orDash(a.Handle),
			orDash(a.Email),
			credText,
		)
	}
	_ = tw.Flush()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// mintEmailLoginToken stores the same single-use sturdyRef the email login
// form creates (sendEmailAuthToken), returning the plaintext token for the
// caller to print. Only its sha256 hash is stored in the database.
func mintEmailLoginToken(db database.DB, addr string, now time.Time) (string, error) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := system.NewRootSystemObjectId(seg)
	if err != nil {
		return "", err
	}
	if err := oid.SetEmailLoginToken(addr); err != nil {
		return "", err
	}
	token := tokenutil.Gen128Base64()

	tx, err := db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     []byte(token),
			OwnerType: "external",
			Owner:     "",
		},
		database.SturdyRefValue{
			Expires:  now.Add(emailLoginTokenLifetime),
			ObjectID: capnp.Struct(oid),
		},
	); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return token, nil
}

// mintSessionCookie inserts a live session row for account and returns the
// sealed sandstorm-user-session cookie value plus the credential it carries.
// The session lookup uses the database row as the authority; using a real
// login credential keeps the role/credential checks in the shell consistent.
func mintSessionCookie(
	db database.DB,
	account accountInfo,
	now time.Time,
) (string, types.Credential, error) {
	if account.Disabled {
		return "", types.Credential{}, errors.New("account is disabled")
	}
	if len(account.Credentials) == 0 {
		return "", types.Credential{}, fmt.Errorf(
			"account %s has no login credential", account.ID,
		)
	}
	cred := account.Credentials[0]
	accountID, err := func() (types.AccountID, error) {
		tx, err := db.Begin()
		if err != nil {
			return "", err
		}
		defer tx.Rollback()
		id, err := tx.CredentialAccountID(cred)
		if err != nil {
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", err
		}
		return id, nil
	}()
	if err != nil {
		return "", types.Credential{}, err
	}
	if accountID != account.ID {
		return "", types.Credential{}, fmt.Errorf(
			"credential %s:%s does not belong to account %s",
			cred.Type, cred.ScopedID, account.ID,
		)
	}

	sessionID := session.GenSessionID()
	tx, err := db.BeginWrite()
	if err != nil {
		return "", types.Credential{}, err
	}
	defer tx.Rollback()
	if err := tx.CreateSession(database.Session{
		ID:         session.IDKey(sessionID),
		AccountID:  account.ID,
		CreatedAt:  now,
		LastSeenAt: now,
		UserAgent:  "tempest-dev-login",
		CSRFToken:  tokenutil.Gen128Base64(),
	}); err != nil {
		return "", types.Credential{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", types.Credential{}, err
	}

	keys, err := session.GetKeys()
	if err != nil {
		return "", types.Credential{}, err
	}
	store := session.NewStore(keys)
	cookie, err := session.UserSession{
		SessionID:  sessionID,
		Credential: cred,
	}.Seal(store)
	if err != nil {
		return "", types.Credential{}, err
	}
	return cookie, cred, nil
}
