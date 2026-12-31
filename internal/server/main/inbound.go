package servermain

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/capnp/email"
	"zenhack.net/go/tempest/capnp/grain"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/mail"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Inbound mail wiring (M17-05): listener lifecycle, delivery, the
// HackEmailSession receive path and the session-authenticated HTTP routes.

const (
	// inboundSMTPDefaultListen matches the INBOUND_SMTP_LISTEN schema default.
	inboundSMTPDefaultListen = "127.0.0.1:2525"
	// inboundSMTPShutdownTimeout bounds how long Close waits for in-flight
	// SMTP connections before force-closing them.
	inboundSMTPShutdownTimeout = 5 * time.Second
	// inboundDeliveryTimeout bounds one storage + app-delivery operation.
	inboundDeliveryTimeout = 30 * time.Second
	// inboundNotificationSubjectLimit keeps an untrusted subject from filling
	// the activity row.
	inboundNotificationSubjectLimit = 200
)

const (
	auditActionInboundSMTPStart  = "inbound_smtp.start"
	auditActionInboundSMTPStop   = "inbound_smtp.stop"
	auditActionInboundSMTPReject = "inbound_smtp.reject"
)

// inboundTLSConfig builds the STARTTLS configuration from the optional
// INBOUND_SMTP_TLS_* pair. Both files must be set together; neither means
// plaintext-only SMTP (still no AUTH).
func (s *server) inboundTLSConfig() (*tls.Config, error) {
	certFile := strings.TrimSpace(s.settings.GetString("INBOUND_SMTP_TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(s.settings.GetString("INBOUND_SMTP_TLS_KEY_FILE"))
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("INBOUND_SMTP_TLS_CERT_FILE and INBOUND_SMTP_TLS_KEY_FILE must be set together")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("loading INBOUND_SMTP_TLS_* certificate: %w", err)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// isLoopbackListen reports whether host:port binds only loopback. An empty
// host means all interfaces, which is not loopback.
func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startInboundSMTP starts the inbound SMTP listener when inbound mail is
// active. It is a no-op when the domain is empty/disabled. The listener runs
// in a server-owned goroutine; stopInboundSMTP is called by Release before the
// database closes.
func (s *server) startInboundSMTP() error {
	s.inboundSMTPMu.Lock()
	already := s.inboundSMTP != nil
	s.inboundSMTPMu.Unlock()
	if already {
		return nil
	}
	cfg := s.inboundMailConfig()
	if !cfg.Active() {
		return nil
	}
	listen := strings.TrimSpace(s.settings.GetString("INBOUND_SMTP_LISTEN"))
	if listen == "" {
		listen = inboundSMTPDefaultListen
	}
	if !isLoopbackListen(listen) {
		s.log.Warn("inbound SMTP is bound to a non-loopback address; Tempest does not perform SPF/DKIM/DMARC validation, so put a filtering MTA in front",
			"listen", listen)
	}
	tlsConfig, err := s.inboundTLSConfig()
	if err != nil {
		return err
	}
	inbound := mail.NewInboundServer(mail.InboundConfig{
		Domain:          cfg.Domain,
		ListenAddr:      listen,
		TLSConfig:       tlsConfig,
		MaxMessageBytes: mail.InboundMaxMessageBytes,
		MaxRecipients:   mail.InboundMaxRecipients,
		MaxSessions:     mail.InboundMaxSessions,
		SenderRate:      time.Second,
	}, s.log, mail.InboundHandler{
		Resolve: func(ctx context.Context, address string) (database.Mailbox, bool, error) {
			// Read the live config so rotating/disabling addresses or turning
			// inbound mail off takes effect without a restart.
			return s.mailStore().ResolveAddress(ctx, s.inboundMailConfig(), address)
		},
		Deliver:  s.deliverInboundMessage,
		OnReject: func(reason string) { s.auditInbound(auditActionInboundSMTPReject, "", reason) },
	})
	addr, err := inbound.ListenAndServe()
	if err != nil {
		return err
	}
	s.inboundSMTPMu.Lock()
	s.inboundSMTP = inbound
	s.inboundSMTPAddr = addr
	s.inboundSMTPTLS = tlsConfig != nil
	s.inboundSMTPMu.Unlock()
	if tlsConfig != nil {
		s.log.Info("inbound SMTP listening with STARTTLS", "address", addr, "domain", cfg.Domain)
	} else {
		s.log.Info("inbound SMTP listening", "address", addr, "domain", cfg.Domain)
	}
	s.auditInbound(auditActionInboundSMTPStart, addr, "domain="+cfg.Domain)
	return nil
}

// stopInboundSMTP stops the listener and waits for in-flight deliveries. It
// records an audit summary with the accepted/rejected counts.
func (s *server) stopInboundSMTP() {
	s.inboundSMTPMu.Lock()
	inbound := s.inboundSMTP
	s.inboundSMTP = nil
	s.inboundSMTPMu.Unlock()
	if inbound == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), inboundSMTPShutdownTimeout)
	err := inbound.Close(ctx)
	cancel()
	if err != nil {
		s.log.Warn("inbound SMTP shutdown incomplete", "error", err)
	}
	accepted, rejected := inbound.Stats()
	s.auditInbound(auditActionInboundSMTPStop, "",
		fmt.Sprintf("accepted=%d rejected=%d", accepted, rejected))
}

// auditInbound records a listener lifecycle/rejection audit row. It never
// includes message bodies or headers.
func (s *server) auditInbound(action, target, detail string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("inbound SMTP audit: begin", "error", err)
		return
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, "", action, target, detail); err != nil {
		s.log.Error("inbound SMTP audit: write", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("inbound SMTP audit: commit", "error", err)
	}
}

// inboundSMTPAddress returns the last bound listener address and whether TLS
// was configured. It is the read side M17-06's admin page will use.
func (s *server) inboundSMTPAddress() (addr string, tlsOn, running bool) {
	s.inboundSMTPMu.Lock()
	defer s.inboundSMTPMu.Unlock()
	return s.inboundSMTPAddr, s.inboundSMTPTLS, s.inboundSMTP != nil
}

// inboundSMTPStats returns the listener state and the live accepted/rejected
// counters since the current listener started. Counters are zero when the
// listener is not running (the last stop record in the audit log has the
// final counts).
func (s *server) inboundSMTPStats() (addr string, tlsOn, running bool, accepted, rejected int64) {
	s.inboundSMTPMu.Lock()
	defer s.inboundSMTPMu.Unlock()
	if s.inboundSMTP != nil {
		accepted, rejected = s.inboundSMTP.Stats()
	}
	return s.inboundSMTPAddr, s.inboundSMTPTLS, s.inboundSMTP != nil, accepted, rejected
}

// deliverInboundMessage stores one accepted message for each mailbox and
// creates the unread activity notification. Any failure rolls back every
// stored copy so the SMTP layer can return a temporary error without leaving
// rows or files behind (R5). The HackEmailSession delivery is best-effort: an
// app that cannot start or refuses the session is logged and never fails SMTP
// acceptance.
func (s *server) deliverInboundMessage(ctx context.Context, mailboxes []database.Mailbox, raw []byte, parsed mail.ParsedMessage) error {
	ctx, cancel := context.WithTimeout(ctx, inboundDeliveryTimeout)
	defer cancel()

	store := s.mailStore()
	cfg := s.inboundMailConfig()
	now := time.Now()
	meta := mail.MessageMeta{
		MessageID: parsed.MessageID,
		Sender:    parsed.Sender,
		Subject:   parsed.Subject,
	}
	stored := make([]database.MailMessage, 0, len(mailboxes))
	rollback := func() {
		for _, m := range stored {
			_ = store.DeleteMessage(ctx, m.ID)
		}
	}
	for _, mb := range mailboxes {
		msg, err := store.StoreMessage(ctx, cfg, mb, raw, meta, now)
		if err != nil {
			rollback()
			return err
		}
		stored = append(stored, msg)
	}
	if err := s.insertInboundActivities(ctx, stored, parsed, now); err != nil {
		rollback()
		return err
	}

	// The app receive path is optional per R8: the stored copy is already
	// fetchable, so a refusal or start failure is only a sanitized diagnostic.
	for _, msg := range stored {
		if err := s.deliverToHackEmailSession(ctx, msg.GrainID, parsed); err != nil {
			s.log.Warn("inbound SMTP: HackEmailSession delivery failed",
				"grain", msg.GrainID, "message", msg.ID, "error", err)
		}
	}
	return nil
}

// insertInboundActivities writes one unread activity row per stored message
// for the grain owner, linking to the grain-scoped fetch path. All rows commit
// together so a failure leaves no partial notification; only the untrusted
// subject and envelope sender are included, never the raw message body.
func (s *server) insertInboundActivities(ctx context.Context, msgs []database.MailMessage, parsed mail.ParsedMessage, now time.Time) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, msg := range msgs {
		owner, err := tx.GrainOwner(msg.GrainID)
		if err != nil {
			return err
		}
		title := "New email"
		if subject := inboundNotificationText(parsed.Subject); subject != "" {
			title = "New email: " + subject
		}
		body := "You have a new message."
		if sender := inboundNotificationText(parsed.Sender); sender != "" {
			body = "From " + sender
		}
		if err := tx.InsertActivity(database.NewActivity{
			GrainID:   msg.GrainID,
			AccountID: owner,
			Path:      "/mail/" + msg.ID,
			TypeID:    0,
			Title:     title,
			Body:      body,
			CreatedAt: now,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// inboundNotificationText folds an untrusted header value to one bounded line.
func inboundNotificationText(s string) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "\uFFFD")), " ")
	runes := []rune(s)
	if len(runes) > inboundNotificationSubjectLimit {
		return string(runes[:inboundNotificationSubjectLimit]) + "…"
	}
	return s
}

// hackMailSession is one cached HackEmailSession capability for a grain.
type hackMailSession struct {
	client hacksession.HackEmailSession
	view   *grainMainView
}

// releaseInboundMailSession releases a grain's cached app receive session.
// Called from dropGrainRuntime so a restarted container never gets a stale
// capability (M17-05 Pitfalls).
func (s *server) releaseInboundMailSession(grainID types.GrainID) {
	s.hackMailMu.Lock()
	sess, ok := s.hackMailSessions[grainID]
	if ok {
		delete(s.hackMailSessions, grainID)
	}
	s.hackMailMu.Unlock()
	if ok && sess != nil && sess.client.IsValid() {
		sess.client.Release()
	}
}

func (s *server) releaseAllInboundMailSessions() {
	s.hackMailMu.Lock()
	sessions := s.hackMailSessions
	s.hackMailSessions = make(map[types.GrainID]*hackMailSession)
	s.hackMailMu.Unlock()
	for _, sess := range sessions {
		if sess != nil && sess.client.IsValid() {
			sess.client.Release()
		}
	}
}

// ensureHackEmailSession returns a cached (or freshly opened) HackEmailSession
// for grainID. The returned client is owned by the caller.
func (s *server) ensureHackEmailSession(ctx context.Context, grainID types.GrainID) (hacksession.HackEmailSession, error) {
	s.hackMailMu.Lock()
	defer s.hackMailMu.Unlock()
	if sess, ok := s.hackMailSessions[grainID]; ok && sess != nil && sess.client.IsValid() {
		return sess.client.AddRef(), nil
	}

	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}
	owner, err := tx.GrainOwner(grainID)
	tx.Rollback()
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}
	if owner == "" {
		return hacksession.HackEmailSession{}, errors.New("grain has no owner")
	}
	profile, accountDisabled, err := s.accountProfile(owner)
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}

	view, err := s.currentGrainView(ctx, grainID)
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}
	defer view.Release()

	viewInfoFut, relViewInfo := view.GetViewInfo(ctx, nil)
	viewInfo, err := viewInfoFut.Struct()
	if err != nil {
		relViewInfo()
		return hacksession.HackEmailSession{}, err
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		relViewInfo()
		return hacksession.HackEmailSession{}, err
	}
	permCount := perms.Len()
	relViewInfo()

	tx, err = s.db.BeginTx(ctx)
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}
	permissions, err := resolvePermissions(tx, owner, grainID, permCount)
	tx.Rollback()
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}

	mainViewPtr := s.currentGrainMainViewPtr(grainID)
	sessIdentity := &identitySession{}
	sessionKeys := capKeys{
		grainID:   grainID,
		accountID: owner,
		sessionID: tokenutil.Gen128Base64(),
	}
	emailCtx := sessionCtxImpl{
		perms:     permissions,
		accountID: owner,
		grainID:   grainID,
		sessionID: sessionKeys.sessionID,
		server:    s,
		opened:    &openedViews{},
		subs:      newSessionWatch(s, owner, grainID, permCount),
		caps:      newAttenuatedCapRegistry(),
		identity:  sessIdentity,
	}
	// M17-16: track the inbound mail session so account disable/delete or
	// grain trash revokes it on an open connection.
	emailCtx.lifecycle = s.trackCapability(sessionKeys, "inbound-email-session", emailCtx.teardown)
	sessionCtx := hacksession.HackSessionContext_ServerToClient(emailCtx)
	newSessionFut, rel := view.NewSession(ctx, func(p grain.UiView_newSession_Params) error {
		userInfo, err := p.NewUserInfo()
		if err != nil {
			return err
		}
		if err := userInfo.SetIdentityId(identityIDForAccount(owner)); err != nil {
			return err
		}
		userPermissions, err := userInfo.NewPermissions(int32(len(permissions)))
		if err != nil {
			return err
		}
		for i, granted := range permissions {
			userPermissions.Set(i, granted)
		}
		if err := s.applyProfileToUserInfo(userInfo, owner, profile); err != nil {
			return err
		}
		// M17-15: the owner's Identity capability, unless the account is
		// disabled; revoked when the session context shuts down. M17-16:
		// register it so account disable/delete or grain trash revokes it.
		if !accountDisabled {
			sessIdentity.attachLifecycle(
				s.trackCapability(sessionKeys, "identity", sessIdentity.setRevoked),
			)
			if err := userInfo.SetIdentity(
				s.identityForProfile(owner, profile, sessIdentity),
			); err != nil {
				return err
			}
		}
		p.SetSessionType(hacksession.HackEmailSession_TypeID)
		_ = p.SetContext(grain.SessionContext(sessionCtx))
		p.SetTabId([]byte(tokenutil.Gen128Base64()))
		return nil
	})
	defer rel()
	newSessionRes, err := newSessionFut.Struct()
	if err != nil {
		return hacksession.HackEmailSession{}, err
	}
	uiSession := newSessionRes.Session()
	client := hacksession.HackEmailSession(capnp.Client(uiSession.AddRef()))
	if s.hackMailSessions == nil {
		s.hackMailSessions = make(map[types.GrainID]*hackMailSession)
	}
	s.hackMailSessions[grainID] = &hackMailSession{client: client, view: mainViewPtr}
	return client.AddRef(), nil
}

// currentGrainMainViewPtr returns the running container's MainView holder, or
// nil. It is used only to detect a restarted container.
func (s *server) currentGrainMainViewPtr(grainID types.GrainID) *grainMainView {
	var view *grainMainView
	s.state.With(func(st *serverState) {
		view = st.containers.viewForGrain(grainID)
	})
	return view
}

// deliverToHackEmailSession sends the parsed message through the app's
// Sandstorm-compatible HackEmailSession receive capability (R8).
func (s *server) deliverToHackEmailSession(ctx context.Context, grainID types.GrainID, parsed mail.ParsedMessage) error {
	// Delivery is activity for the grain: it wakes a sleeping grain and the
	// standby sweep must not suspend it mid-delivery (M17-10 R2).
	endStandby := s.beginGrainActivity(grainID)
	defer endStandby()

	client, err := s.ensureHackEmailSession(ctx, grainID)
	if err != nil {
		return err
	}
	defer client.Release()

	msg, err := buildEmailMessage(parsed)
	if err != nil {
		return err
	}
	fut, rel := client.Send(ctx, func(p email.EmailSendPort_send_Params) error {
		return p.SetEmail(msg)
	})
	defer rel()
	_, err = fut.Struct()
	if err != nil {
		// A dead/restarted container leaves a stale client; drop it so the
		// next delivery opens a fresh session instead of reusing it.
		s.releaseInboundMailSession(grainID)
		return err
	}
	return nil
}

// buildEmailMessage copies the parsed message into a capnp EmailMessage in
// its own segment.
func buildEmailMessage(p mail.ParsedMessage) (email.EmailMessage, error) {
	_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	if err != nil {
		return email.EmailMessage{}, err
	}
	msg, err := email.NewRootEmailMessage(seg)
	if err != nil {
		return email.EmailMessage{}, err
	}
	date := p.Date
	if date.IsZero() {
		date = time.Now()
	}
	msg.SetDate(date.UnixNano())
	setAddr := func(dst email.EmailAddress, a mail.Address) error {
		if err := dst.SetAddress(a.Address); err != nil {
			return err
		}
		return dst.SetName(a.Name)
	}
	from, err := msg.NewFrom()
	if err != nil {
		return email.EmailMessage{}, err
	}
	if err := setAddr(from, p.From); err != nil {
		return email.EmailMessage{}, err
	}
	replyTo, err := msg.NewReplyTo()
	if err != nil {
		return email.EmailMessage{}, err
	}
	if err := setAddr(replyTo, p.ReplyTo); err != nil {
		return email.EmailMessage{}, err
	}
	setList := func(mk func(int32) (email.EmailAddress_List, error), addrs []mail.Address) error {
		if len(addrs) == 0 {
			return nil
		}
		list, err := mk(int32(len(addrs)))
		if err != nil {
			return err
		}
		for i, a := range addrs {
			if err := setAddr(list.At(i), a); err != nil {
				return err
			}
		}
		return nil
	}
	if err := setList(msg.NewTo, p.To); err != nil {
		return email.EmailMessage{}, err
	}
	if err := setList(msg.NewCc, p.Cc); err != nil {
		return email.EmailMessage{}, err
	}
	if err := setList(msg.NewBcc, p.Bcc); err != nil {
		return email.EmailMessage{}, err
	}
	if err := msg.SetMessageId(p.MessageID); err != nil {
		return email.EmailMessage{}, err
	}
	setStrings := func(vals []string, mk func(int32) (capnp.TextList, error)) error {
		if len(vals) == 0 {
			return nil
		}
		list, err := mk(int32(len(vals)))
		if err != nil {
			return err
		}
		for i, v := range vals {
			if err := list.Set(i, v); err != nil {
				return err
			}
		}
		return nil
	}
	if err := setStrings(p.References, msg.NewReferences); err != nil {
		return email.EmailMessage{}, err
	}
	if err := setStrings(p.InReplyTo, msg.NewInReplyTo); err != nil {
		return email.EmailMessage{}, err
	}
	if err := msg.SetSubject(p.Subject); err != nil {
		return email.EmailMessage{}, err
	}
	if err := msg.SetText(p.Text); err != nil {
		return email.EmailMessage{}, err
	}
	if err := msg.SetHtml(p.HTML); err != nil {
		return email.EmailMessage{}, err
	}
	if len(p.Attachments) > 0 {
		list, err := msg.NewAttachments(int32(len(p.Attachments)))
		if err != nil {
			return email.EmailMessage{}, err
		}
		for i, a := range p.Attachments {
			att := list.At(i)
			if err := att.SetContentType(a.ContentType); err != nil {
				return email.EmailMessage{}, err
			}
			if err := att.SetContentDisposition(a.ContentDisposition); err != nil {
				return email.EmailMessage{}, err
			}
			if err := att.SetContentId(a.ContentID); err != nil {
				return email.EmailMessage{}, err
			}
			if err := att.SetContent(a.Content); err != nil {
				return email.EmailMessage{}, err
			}
		}
	}
	return msg, nil
}

// ---- HTTP routes (R6) ----

// authorizeGrainMailAccess checks that the account can see the grain and that
// it is not trashed. It writes the error response on failure.
func (s *server) authorizeGrainMailAccess(w http.ResponseWriter, req *http.Request, grainID types.GrainID, accountID types.AccountID) bool {
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("mail: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mail")
		return false
	}
	defer tx.Rollback()
	trashed, err := tx.GrainTrashed(grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return false
	}
	if err != nil {
		s.log.Error("mail: checking trash state", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mail")
		return false
	}
	if trashed {
		s.writeJSONError(w, http.StatusGone, "grain is in the trash")
		return false
	}
	if _, _, err := lookupPermissions(tx, accountID, grainID); errors.Is(err, ErrNoAccess) {
		s.writeJSONError(w, http.StatusForbidden, "no access to this grain")
		return false
	} else if err != nil {
		s.log.Error("mail: checking permissions", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mail")
		return false
	}
	return true
}

type inboundMailMessageJSON struct {
	ID         string `json:"id"`
	MailboxID  string `json:"mailboxId"`
	GrainID    string `json:"grainId"`
	MessageID  string `json:"messageId,omitempty"`
	Sender     string `json:"sender,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Size       int64  `json:"size"`
	ReceivedAt string `json:"receivedAt"`
	Read       bool   `json:"read"`
}

// handleGrainMailList implements GET /grain/{id}/mail: the caller-visible
// message metadata for a grain (never the message body).
func (s *server) handleGrainMailList(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if !s.authorizeGrainMailAccess(w, req, grainID, accountID) {
		return
	}
	store := s.mailStore()
	messages, err := store.MessagesForGrain(req.Context(), grainID)
	if err != nil {
		s.log.Error("mail: listing messages", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list mail")
		return
	}
	out := make([]inboundMailMessageJSON, 0, len(messages))
	for _, m := range messages {
		out = append(out, inboundMailMessageJSON{
			ID:         m.ID,
			MailboxID:  m.MailboxID,
			GrainID:    string(m.GrainID),
			MessageID:  m.MessageID,
			Sender:     m.Sender,
			Subject:    m.Subject,
			Size:       m.Size,
			ReceivedAt: m.ReceivedAt.UTC().Format(time.RFC3339),
			Read:       m.ReadAt != nil,
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

// loadGrainMailMessage resolves a message id inside grainID, writing 404 when
// it does not exist or belongs to another grain.
func (s *server) loadGrainMailMessage(w http.ResponseWriter, req *http.Request, grainID types.GrainID, messageID string) (database.MailMessage, bool) {
	msg, err := s.mailStore().MessageByID(req.Context(), messageID)
	if errors.Is(err, database.ErrNoSuchMailMessage) || (err == nil && msg.GrainID != grainID) {
		s.writeJSONError(w, http.StatusNotFound, "no such message")
		return database.MailMessage{}, false
	}
	if err != nil {
		s.log.Error("mail: loading message", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load message")
		return database.MailMessage{}, false
	}
	return msg, true
}

// handleGrainMailFetch implements GET /grain/{id}/mail/{messageId}: raw
// message/rfc822 as an attachment, never inline, and never changing read state.
func (s *server) handleGrainMailFetch(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if !s.authorizeGrainMailAccess(w, req, grainID, accountID) {
		return
	}
	msg, ok := s.loadGrainMailMessage(w, req, grainID, mux.Vars(req)["messageId"])
	if !ok {
		return
	}
	raw, err := s.mailStore().ReadMessage(msg.Path)
	if err != nil {
		s.log.Error("mail: reading message file", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load message")
		return
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": msg.ID + ".eml"})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// handleGrainMailRead implements POST /grain/{id}/mail/{messageId}/read: marks
// one message read. Session + CSRF header required.
func (s *server) handleGrainMailRead(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if !s.authorizeGrainMailAccess(w, req, grainID, accountID) {
		return
	}
	msg, ok := s.loadGrainMailMessage(w, req, grainID, mux.Vars(req)["messageId"])
	if !ok {
		return
	}
	if err := s.mailStore().MarkMessageRead(req.Context(), msg.ID, time.Now()); err != nil {
		if errors.Is(err, database.ErrNoSuchMailMessage) {
			s.writeJSONError(w, http.StatusNotFound, "no such message")
			return
		}
		s.log.Error("mail: marking message read", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not update message")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true, "read": true})
}

// handleGrainMailDelete implements DELETE /grain/{id}/mail/{messageId}:
// deletes one message row and its file. Session + CSRF header required.
func (s *server) handleGrainMailDelete(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if !s.authorizeGrainMailAccess(w, req, grainID, accountID) {
		return
	}
	msg, ok := s.loadGrainMailMessage(w, req, grainID, mux.Vars(req)["messageId"])
	if !ok {
		return
	}
	if err := s.mailStore().DeleteMessage(req.Context(), msg.ID); err != nil {
		if errors.Is(err, database.ErrNoSuchMailMessage) {
			s.writeJSONError(w, http.StatusNotFound, "no such message")
			return
		}
		s.log.Error("mail: deleting message", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not delete message")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
