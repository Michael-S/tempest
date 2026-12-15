package servermain

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

// displayNameOf returns the profile's display name, or "" when the stored
// profile has none (an account created before the field was filled).
func displayNameOf(profile identity.Profile) string {
	dn, err := profile.DisplayName()
	if err != nil {
		return ""
	}
	name, err := dn.DefaultText()
	if err != nil {
		return ""
	}
	return name
}

const (
	// notifyTick is how often the batching loop drains its queue. It is one
	// minute so a quiet mention still leaves within a minute, while a burst
	// collapses into one message.
	notifyTick = time.Minute

	// emailMinInterval is the per-account floor between digest emails (R1:
	// at most one email per hour per user). Mentions that arrive during the
	// hour stay queued and go out as one digest when it ends.
	emailMinInterval = time.Hour

	// emailDigestLimit caps how many unread mentions one email lists. The
	// rest stay unread and are listed by the next digest.
	emailDigestLimit = 50
)

// notifier batches and sends the activity email digest (M4-06b).
//
// Activity writes never talk to SMTP: recordActivity only calls enqueue, which
// stores one flag per recipient under a mutex. The loop then sends one message
// per queued account, concurrently, so a slow relay or one stuck recipient
// cannot hold up another (R3). SMTP settings are read live on every send,
// because they are not restart-required (M3-07a).
//
// lastSent is in memory on purpose: the hour floor is a spam guard, not a
// durable promise, and losing it on restart can at worst send one extra digest.
type notifier struct {
	log      *slog.Logger
	db       database.DB
	settings settings.Source
	// send is the SMTP seam. nil means use SMTPConfig.SendMail.
	send func(SMTPConfig, []string, []byte) error
	// baseURL returns the external base URL used in links. It is a function
	// so a test can keep it fixed while the server config changes.
	baseURL func() string
	now     func() time.Time

	mu       sync.Mutex
	pending  map[types.AccountID]bool
	lastSent map[types.AccountID]time.Time

	tick time.Duration
}

func newNotifier(lg *slog.Logger, db database.DB, src settings.Source, baseURL func() string) *notifier {
	return &notifier{
		log:      lg,
		db:       db,
		settings: src,
		baseURL:  baseURL,
		now:      time.Now,
		pending:  make(map[types.AccountID]bool),
		lastSent: make(map[types.AccountID]time.Time),
		tick:     notifyTick,
	}
}

// enqueue records that accountID has a new mention worth emailing. It never
// blocks and never touches the database: the RPC that recorded the activity
// returns immediately (Pitfalls).
func (n *notifier) enqueue(accountID types.AccountID) {
	if n == nil || accountID == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pending[accountID] = true
}

// enqueueAll queues several mentioned recipients at once.
func (n *notifier) enqueueAll(accountIDs []types.AccountID) {
	for _, acct := range accountIDs {
		n.enqueue(acct)
	}
}

// run drains the queue every tick until ctx is cancelled.
func (n *notifier) run(ctx context.Context) {
	ticker := time.NewTicker(n.tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.flush(n.now())
		}
	}
}

// flush sends one digest per queued account and returns once every send has
// finished. It is the loop's tick body; tests call it directly.
func (n *notifier) flush(now time.Time) {
	n.mu.Lock()
	accounts := make([]types.AccountID, 0, len(n.pending))
	for acct := range n.pending {
		accounts = append(accounts, acct)
	}
	n.pending = make(map[types.AccountID]bool, len(accounts))
	n.mu.Unlock()

	var wg sync.WaitGroup
	for _, acct := range accounts {
		acct := acct
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.sendDigest(acct, now)
		}()
	}
	wg.Wait()
}

// sendDigest decides whether acct should receive a digest now and sends it.
// Every skip path is silent; every SMTP failure is logged with the recipient
// id and the provider's error, never the body or the credential.
func (n *notifier) sendDigest(acct types.AccountID, now time.Time) {
	// Demo mode never sends email (M5-07 R5): the feed is still available,
	// but digests are dropped rather than queued forever.
	if n.settings != nil && n.settings.GetBool("DEMO_MODE") {
		return
	}
	n.mu.Lock()
	last, sent := n.lastSent[acct]
	n.mu.Unlock()
	if sent && now.Sub(last) < emailMinInterval {
		// Within the hour floor: put the account back so the backlog goes
		// out when the hour ends. The re-queue happens before any database
		// work, so the wait costs one map write per tick.
		n.enqueue(acct)
		return
	}

	cfg := SMTPConfigFromSettings(n.settings)
	if cfg.Host == "" || cfg.Port == "" || cfg.Username == "" {
		// No relay: the feed is the only notification surface. Dropping the
		// queue entry is right; an unconfigured server must not accumulate
		// work forever.
		return
	}

	tx, err := n.db.Begin()
	if err != nil {
		n.log.Error("notify: beginning transaction", "error", err)
		n.enqueue(acct)
		return
	}
	defer tx.Rollback()

	wants, err := tx.AccountWantsEmailNotifications(acct)
	if err != nil {
		n.log.Error("notify: reading email preference", "error", err, "recipient", acct)
		return
	}
	if !wants {
		return
	}
	addrs, err := tx.AccountLoginEmails(acct)
	if err != nil {
		n.log.Error("notify: reading email credential", "error", err, "recipient", acct)
		return
	}
	if len(addrs) == 0 {
		// R1: only a verified email credential is a delivery address, so an
		// OAuth-only or dev account gets no email.
		return
	}
	mentions, err := tx.UnreadMentionsForAccount(acct, emailDigestLimit)
	if err != nil {
		n.log.Error("notify: reading mentions", "error", err, "recipient", acct)
		return
	}
	if len(mentions) == 0 {
		return
	}
	names := make(map[types.AccountID]string, 2)
	for _, m := range mentions {
		if m.ActorID == "" || m.ActorID == acct {
			continue
		}
		if _, ok := names[m.ActorID]; ok {
			continue
		}
		profile, err := tx.AccountProfile(m.ActorID)
		if err != nil {
			continue
		}
		names[m.ActorID] = displayNameOf(profile)
	}
	if err := tx.Commit(); err != nil {
		n.log.Error("notify: commit", "error", err)
		return
	}

	msg := n.buildDigest(addrs[0], cfg.Username, mentions, names)
	send := n.send
	if send == nil {
		send = func(c SMTPConfig, to []string, msg []byte) error {
			return c.SendMail(to, msg)
		}
	}
	if err := send(cfg, addrs, msg); err != nil {
		// R3: the failure is this recipient's problem only; the flush loop
		// has already moved on, and the rows stay unread for the next
		// attempt. The account is not re-queued, so a dead relay does not
		// produce one error per minute.
		n.log.Error("notify: sending digest", "error", err, "recipient", acct)
		return
	}
	n.mu.Lock()
	n.lastSent[acct] = now
	n.mu.Unlock()
}

// buildDigest renders the plain-text message. Every app-provided value is
// folded to a single line first: the subject comes from the grain title, and a
// newline in it would let an app forge headers (R7).
func (n *notifier) buildDigest(to, from string, mentions []database.ActivityDigestEntry, names map[types.AccountID]string) []byte {
	root := ""
	if n.baseURL != nil {
		root = n.baseURL()
	}
	subject := fmt.Sprintf("New activity on %s", root)
	if g := foldLine(mentions[0].GrainTitle); g != "" {
		subject = fmt.Sprintf("New activity in %s", g)
	}

	var body strings.Builder
	fmt.Fprintf(&body, "To: %s\r\n", to)
	fmt.Fprintf(&body, "From: %s\r\n", from)
	fmt.Fprintf(&body, "Subject: %s\r\n", foldLine(subject))
	body.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	body.WriteString("\r\n")
	if len(mentions) == 1 {
		body.WriteString("You were mentioned in a grain on " + root + ".\r\n")
	} else {
		fmt.Fprintf(&body, "You were mentioned %d times on %s.\r\n", len(mentions), root)
	}
	body.WriteString("\r\n")
	for _, m := range mentions {
		who := names[m.ActorID]
		if who == "" {
			who = "Someone"
		}
		title := foldLine(m.Title)
		grain := foldLine(m.GrainTitle)
		switch {
		case title != "" && title != grain:
			fmt.Fprintf(&body, "* %s in %s: %s\r\n", who, grain, title)
		default:
			fmt.Fprintf(&body, "* %s in %s\r\n", who, grain)
		}
		body.WriteString("  " + grainLink(root, m.GrainID, m.Path) + "\r\n")
		body.WriteString("\r\n")
	}
	body.WriteString("You can turn these emails off on your account profile page.\r\n")
	return []byte(body.String())
}

// grainLink builds the shell URL for one event, the same `#/grain/<id><path>`
// form viewActivityItem navigates to.
func grainLink(baseURL string, grainID types.GrainID, path string) string {
	link := strings.TrimRight(baseURL, "/") + "/#/grain/" + string(grainID)
	if p := strings.TrimLeft(path, "/"); p != "" {
		link += "/" + p
	}
	return link
}

// foldLine makes a value safe for a one-line header or body entry: control
// characters (including CR/LF) become spaces and runs of whitespace collapse.
func foldLine(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
