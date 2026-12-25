package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/email"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/mail"
)

// fakeHackEmailSession records email.EmailMessage sends from the platform's
// HackEmailSession delivery (M17-05 R8).
type fakeHackEmailSession struct {
	mu    sync.Mutex
	calls int
	err   error
	sent  []recordedEmail
}

type recordedEmail struct {
	subject   string
	text      string
	html      string
	from      string
	to        []string
	messageID string
}

func (f *fakeHackEmailSession) Send(_ context.Context, p email.EmailSendPort_send) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	msg, err := p.Args().Email()
	if err != nil {
		return err
	}
	var rec recordedEmail
	rec.subject, _ = msg.Subject()
	rec.text, _ = msg.Text()
	rec.html, _ = msg.Html()
	rec.messageID, _ = msg.MessageId()
	if from, err := msg.From(); err == nil {
		rec.from, _ = from.Address()
	}
	if to, err := msg.To(); err == nil {
		for i := 0; i < to.Len(); i++ {
			a, _ := to.At(i).Address()
			rec.to = append(rec.to, a)
		}
	}
	f.sent = append(f.sent, rec)
	return nil
}

func (f *fakeHackEmailSession) HintAddress(context.Context, email.EmailSendPort_hintAddress) error {
	return nil
}

var _ hacksession.HackEmailSession_Server = (*fakeHackEmailSession)(nil)

// inboundMailFixture builds a server with a live mailbox and a running
// listener on an ephemeral loopback port. The fake container keeps the R8
// HackEmailSession path off the real sandbox.
func inboundMailFixture(t *testing.T) (*server, *fakeMainView, *http.Cookie, *http.Cookie, string) {
	t.Helper()
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	t.Setenv("INBOUND_SMTP_LISTEN", "127.0.0.1:0")

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	aliceCred := addTestCredential(t, tx, "id_alice")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())

	oldMailDir := mailDir
	mailDir = t.TempDir()
	t.Cleanup(func() { mailDir = oldMailDir })

	srv, store := newTestServer(t, db)
	alice := addLiveSession(t, srv, store, aliceCred)
	bob := addLiveSession(t, srv, store, bobCred)

	view := &fakeMainView{permissionCount: 1, hackEmailServer: &fakeHackEmailSession{}}
	installFakeContainer(srv, view)
	if _, err := srv.mailStore().CreateMailbox(context.Background(), "grain123", time.Now()); err != nil {
		t.Fatalf("creating mailbox: %v", err)
	}
	if err := srv.startInboundSMTP(); err != nil {
		t.Fatalf("starting inbound SMTP: %v", err)
	}
	t.Cleanup(srv.stopInboundSMTP)
	addr, _, running := srv.inboundSMTPAddress()
	require.True(t, running)
	require.NotEmpty(t, addr)
	return srv, view, alice, bob, addr
}

func activeMailboxAddress(t *testing.T, srv *server) string {
	t.Helper()
	mb, err := srv.mailStore().ActiveMailboxForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	return mb.ID + "@mail.example.com"
}

func smtpCode(err error) int {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code
	}
	return 0
}

func sendSMTP(addr, from string, rcpts []string, raw string) error {
	c, err := smtp.Dial(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(raw)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func sampleInboundMessage(to, subject, body string) string {
	return "From: Alice <alice@example.org>\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"Message-ID: <sample@example.org>\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" + body + "\r\n"
}

func onlyMailMessage(t *testing.T, srv *server) database.MailMessage {
	t.Helper()
	msgs, err := srv.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	return msgs[0]
}

func TestInboundSMTPRejectsUnknownAddressWith550(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	_ = srv
	unknown := strings.Repeat("a", 22) + "@mail.example.com"

	c, err := smtp.Dial(addr)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.Mail("sender@example.org"))
	err = c.Rcpt(unknown)
	require.Error(t, err)
	assert.Equal(t, 550, smtpCode(err), "unknown address must look like any other refused recipient")

	// A revoked address is indistinguishable from an unknown one.
	mb := srv.mailStore()
	live, err := mb.ActiveMailboxForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	require.NoError(t, mb.RevokeMailbox(context.Background(), "grain123", time.Now()))
	err = c.Rcpt(live.ID + "@mail.example.com")
	require.Error(t, err)
	assert.Equal(t, 550, smtpCode(err))
}

func TestInboundSMTPRejectsOtherDomainNoRelay(t *testing.T) {
	_, _, _, _, addr := inboundMailFixture(t)
	c, err := smtp.Dial(addr)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.Mail("sender@example.org"))
	err = c.Rcpt("someone@other.example.org")
	require.Error(t, err)
	assert.Equal(t, 550, smtpCode(err))
}

func TestInboundSMTPRejectsOwnDomainSender(t *testing.T) {
	_, _, _, _, addr := inboundMailFixture(t)
	c, err := smtp.Dial(addr)
	require.NoError(t, err)
	defer c.Close()
	err = c.Mail("spoof@mail.example.com")
	require.Error(t, err)
	assert.Equal(t, 550, smtpCode(err))
}

func TestInboundSMTPMessageSizeAndRecipientLimits(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)

	// 100 recipients are accepted; the 101st is a permanent 552 failure.
	c, err := smtp.Dial(addr)
	require.NoError(t, err)
	require.NoError(t, c.Mail("sender@example.org"))
	for i := 0; i < mail.InboundMaxRecipients; i++ {
		require.NoError(t, c.Rcpt(rcpt), "recipient %d", i)
	}
	err = c.Rcpt(rcpt)
	require.Error(t, err)
	assert.Equal(t, 552, smtpCode(err))
	require.NoError(t, c.Close())

	// A message over the 25 MiB cap is refused with 552 and not stored.
	line := strings.Repeat("x", 76) + "\r\n"
	body := strings.Repeat(line, (mail.InboundMaxMessageBytes/len(line))+16)
	raw := "From: a@example.org\r\nTo: " + rcpt + "\r\nSubject: big\r\n\r\n" + body
	err = sendSMTP(addr, "big@example.org", []string{rcpt}, raw)
	require.Error(t, err)
	assert.Equal(t, 552, smtpCode(err))
	msgs, err := srv.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	assert.Empty(t, msgs)
}

func TestInboundSMTPGroupedAndUndisclosedRecipients(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)
	raw := "From: Alice <alice@example.org>\r\n" +
		"To: undisclosed-recipients:;\r\n" +
		"Cc: Team: bob@example.org, carol@example.org;\r\n" +
		"Subject: Grouped\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\nhello\r\n"
	require.NoError(t, sendSMTP(addr, "sender@example.org", []string{rcpt}, raw))

	row := onlyMailMessage(t, srv)
	stored, err := srv.mailStore().ReadMessage(row.Path)
	require.NoError(t, err)
	parsed, err := mail.ParseMessage(stored, "sender@example.org")
	require.NoError(t, err)
	assert.Empty(t, parsed.To, "undisclosed-recipients yields no mailboxes")
	require.Len(t, parsed.Cc, 2, "group addresses are flattened")
	assert.Equal(t, "Grouped", parsed.Subject)
	assert.Contains(t, parsed.Text, "hello")
}

func TestInboundSMTPStoresCancelledOnFailure(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)

	// Make the mail root unusable by replacing it with a regular file: storage
	// must fail, every copy must be rolled back, and SMTP must answer 451.
	bad := filepath.Join(t.TempDir(), "mail-root")
	require.NoError(t, os.WriteFile(bad, []byte("not a directory"), 0o600))
	old := mailDir
	mailDir = bad
	t.Cleanup(func() { mailDir = old })

	err := sendSMTP(addr, "sender@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "will fail", "body"))
	require.Error(t, err)
	assert.Equal(t, 451, smtpCode(err))

	mailDir = old
	msgs, err := srv.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	assert.Empty(t, msgs)
	// No stray files in the real mail root either.
	entries, err := os.ReadDir(old)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestInboundSMTPStopsWithServerShutdown(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	srv.stopInboundSMTP()

	_, _, running := srv.inboundSMTPAddress()
	assert.False(t, running)
	conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
	}
	assert.Error(t, err, "listener must stop accepting connections")
}

func TestInboundSMTPDeliversToHackEmailSession(t *testing.T) {
	srv, view, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)
	session := view.hackEmailServer.(*fakeHackEmailSession)

	require.NoError(t, sendSMTP(addr, "first@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "first subject", "first body")))
	assert.Equal(t, uint64(hacksession.HackEmailSession_TypeID), view.gotSessionType)
	assert.Equal(t, 1, view.newSessionCalls)
	require.Len(t, session.sent, 1)
	assert.Equal(t, "first subject", session.sent[0].subject)
	assert.Equal(t, "first body", strings.TrimSpace(session.sent[0].text))
	assert.Equal(t, "alice@example.org", session.sent[0].from,
		"the parsed message carries the From header mailbox")
	assert.Equal(t, []string{rcpt}, session.sent[0].to)
	row := onlyMailMessage(t, srv)
	assert.Equal(t, "first@example.org", row.Sender,
		"the recorded sender is the SMTP envelope sender, not the From header")

	// A second message reuses the same session capability (R8).
	require.NoError(t, sendSMTP(addr, "second@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "second subject", "second body")))
	assert.Equal(t, 1, view.newSessionCalls, "the HackEmailSession capability must be reused")
	require.Len(t, session.sent, 2)
	assert.Equal(t, "second subject", session.sent[1].subject)
}

func TestInboundSMTPHackEmailSessionFailureDoesNotRejectMail(t *testing.T) {
	srv, view, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)

	// newSession refuses: SMTP still accepts and stores the message.
	view.hackSessionErr = errors.New("app refused session")
	require.NoError(t, sendSMTP(addr, "one@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "accepted despite session", "body")))
	msgs, err := srv.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	require.Len(t, msgs, 1)

	// send refuses too; the stored copy stays fetchable.
	view.hackSessionErr = nil
	view.hackEmailServer = &fakeHackEmailSession{err: errors.New("refused email")}
	require.NoError(t, sendSMTP(addr, "two@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "accepted despite send", "body")))
	msgs, err = srv.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	assert.Len(t, msgs, 2)
}

func TestInboundMailFetchRequiresGrainSessionAndIsAttachment(t *testing.T) {
	srv, _, alice, bob, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)
	raw := sampleInboundMessage(rcpt, "fetch me", "secret body text")
	require.NoError(t, sendSMTP(addr, "sender@example.org", []string{rcpt}, raw))
	row := onlyMailMessage(t, srv)

	// No session: 401. Another user with no grant: 403.
	rec := mailboxJSONRequest(t, srv, nil, "GET", "/grain/grain123/mail/"+row.ID, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = mailboxJSONRequest(t, srv, bob, "GET", "/grain/grain123/mail/"+row.ID, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Listing also requires access.
	rec = mailboxJSONRequest(t, srv, nil, "GET", "/grain/grain123/mail", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = mailboxJSONRequest(t, srv, bob, "GET", "/grain/grain123/mail", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "GET", "/grain/grain123/mail", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var list struct {
		Messages []inboundMailMessageJSON `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Messages, 1)
	assert.Equal(t, row.ID, list.Messages[0].ID)
	assert.False(t, list.Messages[0].Read)

	// The raw fetch is an attachment and never inline HTML.
	rec = mailboxJSONRequest(t, srv, alice, "GET", "/grain/grain123/mail/"+row.ID, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "message/rfc822", rec.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "attachment")
	assert.Contains(t, rec.Body.String(), "secret body text")
	// Fetching must not mark the message read (R6).
	after, err := srv.mailStore().MessageByID(context.Background(), row.ID)
	require.NoError(t, err)
	assert.Nil(t, after.ReadAt, "the raw fetch route must not change read state")

	// A message id from another grain is not reachable through this grain.
	other := database.MailMessage{
		ID: row.ID, MailboxID: "other", GrainID: "grain999", ReceivedAt: time.Now(),
		Path: row.Path,
	}
	_ = other
	rec = mailboxJSONRequest(t, srv, alice, "GET", "/grain/grain999/mail/"+row.ID, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestInboundMailReadAndDeleteRequireSessionAndCSRF(t *testing.T) {
	srv, _, alice, bob, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)
	require.NoError(t, sendSMTP(addr, "sender@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "read/delete", "body")))
	row := onlyMailMessage(t, srv)
	csrf := csrfFor(t, srv, alice)

	// Read requires a session, grain access and the CSRF header.
	rec := mailboxJSONRequest(t, srv, nil, "POST", "/grain/grain123/mail/"+row.ID+"/read", csrf)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = mailboxJSONRequest(t, srv, bob, "POST", "/grain/grain123/mail/"+row.ID+"/read", csrfFor(t, srv, bob))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mail/"+row.ID+"/read", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mail/"+row.ID+"/read", csrf)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	got, err := srv.mailStore().MessageByID(context.Background(), row.ID)
	require.NoError(t, err)
	require.NotNil(t, got.ReadAt)
	assert.False(t, got.ReadAt.IsZero())

	// Delete has the same CSRF/session rules.
	rec = mailboxJSONRequest(t, srv, alice, "DELETE", "/grain/grain123/mail/"+row.ID, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "DELETE", "/grain/grain123/mail/"+row.ID, csrf)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, err = srv.mailStore().MessageByID(context.Background(), row.ID)
	assert.ErrorIs(t, err, database.ErrNoSuchMailMessage)
}

func TestInboundSMTPMessageSurvivesRestart(t *testing.T) {
	srv, _, _, _, addr := inboundMailFixture(t)
	rcpt := activeMailboxAddress(t, srv)
	require.NoError(t, sendSMTP(addr, "sender@example.org", []string{rcpt},
		sampleInboundMessage(rcpt, "persisted", "body")))
	row := onlyMailMessage(t, srv)

	// Stop this server's listener and rebuild the server over the same DB and
	// mail directory; the stored message must still be there.
	srv.stopInboundSMTP()
	srv2, _ := newTestServer(t, srv.db)
	if err := srv2.startInboundSMTP(); err != nil {
		t.Fatalf("restarting inbound SMTP: %v", err)
	}
	t.Cleanup(srv2.stopInboundSMTP)
	msgs, err := srv2.mailStore().MessagesForGrain(context.Background(), "grain123")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, row.ID, msgs[0].ID)
}
