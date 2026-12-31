package servermain

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

// Demo mode (M5-07).
//
// DEMO_MODE=true makes the server delete all user data on a schedule so a
// public instance can be tried without accumulating state. The reset keeps
// admins that existed at startup (and any accounts named by DEMO_KEEP_ACCOUNTS)
// and keeps app packages unless DEMO_RESET_APPS is set.

const (
	// defaultDemoResetInterval is used when DEMO_RESET_INTERVAL is empty or
	// unparseable. The schema default is 24h; this is the fallback.
	defaultDemoResetInterval = 24 * time.Hour
)

// demoSandstormDir is the data directory whose backup.lock the reset checks.
// It is a variable so tests can point it at a temp directory; production
// leaves it at the compiled installation path.
var demoSandstormDir = filepath.Join(config.Localstatedir, "sandstorm")

// demoModeEnabled reports the live DEMO_MODE setting.
func (s *server) demoModeEnabled() bool {
	return s.settings != nil && s.settings.GetBool("DEMO_MODE")
}

// offlineModeEnabled reports the live OFFLINE_MODE setting.
func (s *server) offlineModeEnabled() bool {
	return s.settings != nil && s.settings.GetBool("OFFLINE_MODE")
}

// parseDemoInterval parses DEMO_RESET_INTERVAL. An empty value is the default;
// a non-positive or malformed value is an error.
func parseDemoInterval(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultDemoResetInterval, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("DEMO_RESET_INTERVAL %q: %w", raw, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("DEMO_RESET_INTERVAL %q must be positive", raw)
	}
	return d, nil
}

// formatDemoInterval renders a duration as a human phrase: "24 hours",
// "1 hour", "2 minutes", or the Go duration string for anything else.
func formatDemoInterval(d time.Duration) string {
	if d%time.Hour == 0 {
		n := int64(d / time.Hour)
		if n == 1 {
			return "1 hour"
		}
		return strconv.FormatInt(n, 10) + " hours"
	}
	if d%time.Minute == 0 {
		n := int64(d / time.Minute)
		if n == 1 {
			return "1 minute"
		}
		return strconv.FormatInt(n, 10) + " minutes"
	}
	return d.String()
}

// demoBannerInfo returns the banner text and human-readable reset interval for
// display. Both are empty when demo mode is off.
func demoBannerInfo(src settings.Source) (bannerText, interval string) {
	if src == nil || !src.GetBool("DEMO_MODE") {
		return "", ""
	}
	bannerText = strings.TrimSpace(src.GetString("DEMO_BANNER_TEXT"))
	if d, err := parseDemoInterval(src.GetString("DEMO_RESET_INTERVAL")); err == nil {
		interval = formatDemoInterval(d)
	} else {
		// A bad value was already logged at startup; the login page should
		// still show the default cadence rather than nothing.
		interval = formatDemoInterval(defaultDemoResetInterval)
	}
	return bannerText, interval
}

// demoPageBanner returns the banner and notice strings for an HTML page.
func (s *server) demoPageBanner() (banner, notice string) {
	var interval string
	banner, interval = demoBannerInfo(s.settings)
	if interval != "" {
		notice = "This instance resets every " + interval + "."
	}
	return banner, notice
}

// captureDemoAdmins snapshots the accounts with the admin role at server
// startup: those are the bootstrap admins a demo reset must keep. Accounts
// promoted later are not in the snapshot (they can be listed in
// DEMO_KEEP_ACCOUNTS if they should survive).
func (s *server) captureDemoAdmins() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	accounts, _, err := tx.ListAccounts("", 0, 0)
	if err != nil {
		return err
	}
	keep := make(map[types.AccountID]struct{})
	for _, a := range accounts {
		if a.Role.IsValid() && a.Role.Encompasses(types.RoleAdmin) {
			keep[a.ID] = struct{}{}
		}
	}
	s.demoMu.Lock()
	s.demoKeepAdmins = keep
	s.demoMu.Unlock()
	return nil
}

// startDemoReset starts the scheduled reset job when DEMO_MODE is enabled. It
// logs a warning so a demo server cannot be mistaken for a production one.
func (s *server) startDemoReset() {
	if !s.demoModeEnabled() {
		return
	}
	interval, err := parseDemoInterval(s.settings.GetString("DEMO_RESET_INTERVAL"))
	if err != nil {
		s.log.Error("demo mode: invalid reset interval; disabling demo resets", "error", err)
		return
	}
	if err := s.captureDemoAdmins(); err != nil {
		s.log.Error("demo mode: snapshotting admin accounts", "error", err)
	}
	s.log.Warn("DEMO MODE ENABLED: all user data will be reset periodically",
		"interval", formatDemoInterval(interval))
	ctx, cancel := context.WithCancel(context.Background())
	s.demoCancel = cancel
	go s.demoResetLoop(ctx, interval)
}

func (s *server) demoResetLoop(ctx context.Context, interval time.Duration) {
	defer close(s.demoDone)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.demoReset(); err != nil {
				s.log.Error("demo reset failed", "error", err)
			}
		}
	}
}

// keepPatterns parses DEMO_KEEP_ACCOUNTS into lower-case entries. Entries are
// account ids, handles or email addresses.
func keepPatterns(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func accountMatchesKeep(a database.AccountSummary, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	id := strings.ToLower(string(a.ID))
	handle := strings.ToLower(a.Handle)
	email := strings.ToLower(a.Email)
	for _, p := range patterns {
		if p == id || (handle != "" && p == handle) || (email != "" && p == email) {
			return true
		}
	}
	return false
}

// demoReset deletes all user data. The database rows are deleted in one
// transaction; container stops, directory removal and package uninstall happen
// after the commit. It skips the run (returning nil) when a backup holds the
// shared lock or another reset is already running.
func (s *server) demoReset() error {
	s.demoMu.Lock()
	if s.demoRunning {
		s.demoMu.Unlock()
		s.log.Info("skipping demo reset: another reset is already running")
		return nil
	}
	s.demoRunning = true
	keepAdmins := make(map[types.AccountID]struct{}, len(s.demoKeepAdmins))
	for id := range s.demoKeepAdmins {
		keepAdmins[id] = struct{}{}
	}
	s.demoMu.Unlock()
	defer func() {
		s.demoMu.Lock()
		s.demoRunning = false
		s.demoMu.Unlock()
	}()

	// R3: do not delete grains while a backup is copying them. The lock is
	// held until the filesystem cleanup below finishes, so a backup that
	// starts during the reset waits for it.
	lock, err := backup.TryAcquireLock(s.demoSandstormDir())
	if errors.Is(err, backup.ErrLocked) {
		s.log.Info("skipping demo reset: a backup is in progress")
		return nil
	}
	if err != nil {
		return fmt.Errorf("acquiring backup lock: %w", err)
	}
	defer func() { _ = lock.Release() }()

	patterns := keepPatterns(s.settings.GetString("DEMO_KEEP_ACCOUNTS"))
	resetApps := s.settings.GetBool("DEMO_RESET_APPS")

	var (
		grainIDs    []types.GrainID
		pkgIDs      []types.ID[database.Package]
		sessionIDs  []string
		deletedAcct int
		keptAcct    int
		activityN   int64
		invitesN    int64
	)

	tx, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	accounts, _, err := tx.ListAccounts("", 0, 0)
	if err != nil {
		return err
	}
	if grainIDs, err = tx.AllGrainIDs(); err != nil {
		return err
	}
	if resetApps {
		if pkgIDs, err = tx.AllPackageIDs(); err != nil {
			return err
		}
	} else {
		// Keeping packages while deleting their owners would break the
		// ownerAccountId foreign key; widen them to global instead.
		if err := tx.MakeAllPackagesGlobal(); err != nil {
			return err
		}
	}
	for _, id := range grainIDs {
		if err := tx.PermanentlyDeleteGrain(id); err != nil {
			return err
		}
	}
	if sessionIDs, err = tx.DeleteAllSessions(); err != nil {
		return err
	}
	if activityN, err = tx.DeleteAllActivity(); err != nil {
		return err
	}
	if invitesN, err = tx.DeleteAllInvites(); err != nil {
		return err
	}
	if resetApps {
		for _, id := range pkgIDs {
			if err := tx.DeletePackage(id); err != nil {
				return err
			}
		}
	}
	for _, a := range accounts {
		if _, ok := keepAdmins[a.ID]; ok && a.Role.IsValid() && a.Role.Encompasses(types.RoleAdmin) {
			keptAcct++
			continue
		}
		if accountMatchesKeep(a, patterns) {
			keptAcct++
			continue
		}
		if err := tx.DeleteAccount(a.ID); err != nil {
			return err
		}
		deletedAcct++
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// The sessions table check rejects the cookies from here on; marking the
	// ids revoked also invalidates the validator's 30-second positive cache.
	for _, id := range sessionIDs {
		s.sessionValidator.MarkRevoked(id)
	}
	// M17-16: a demo reset ends every session and removes grains/accounts,
	// so no capability handed to an app may survive it.
	s.revokeCapabilities(capFilter{})

	// Filesystem cleanup after the commit. purgeGrain stops and waits the
	// container, removes the directory and is a DB no-op for an already
	// deleted row.
	for _, id := range grainIDs {
		if err := s.purgeGrain(id); err != nil {
			s.log.Error("demo reset: purging grain", "grain", id, "error", err)
		}
	}
	if resetApps {
		for _, id := range pkgIDs {
			s.removePackageDir(id)
		}
	}

	s.log.Info("demo reset complete",
		"grains", len(grainIDs),
		"accounts_deleted", deletedAcct,
		"accounts_kept", keptAcct,
		"sessions", len(sessionIDs),
		"activity", activityN,
		"invites", invitesN,
		"packages", len(pkgIDs),
	)
	return nil
}
