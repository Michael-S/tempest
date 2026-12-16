package servermain

import (
	"bytes"
	"context"
	"mime"
	"net/mail"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/email"
	"zenhack.net/go/tempest/capnp/grain"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// sentEmail is what the fake SMTP seam captured for one Send.
type sentEmail struct {
	cfg      SMTPConfig
	envelope []string
	raw      []byte
}

// newEmailServer returns a server with SMTP configured (stored in the
// settings table, not the environment), the grain and owner the tests send
// as, and the messages captured by the fake relay.
func newEmailServer(t *testing.T) (*server, database.DB, *[]sentEmail) {
	t.Helper()
	// Force the database layer: an empty env value falls through to the
	// settings table, which is where the test writes.
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_USERNAME", "")
	t.Setenv("SMTP_PASSWORD", "")

	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	setSetting(t, db, "SMTP_HOST", "relay.example")
	setSetting(t, db, "SMTP_PORT", "587")
	setSetting(t, db, "SMTP_USERNAME", "mailer@example.com")
	setSetting(t, db, "SMTP_PASSWORD", "hunter2")

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	var sent []sentEmail
	srv.smtpSend = func(cfg SMTPConfig, to []string, raw []byte) error {
		sent = append(sent, sentEmail{cfg: cfg, envelope: to, raw: raw})
		return nil
	}
	return srv, db, &sent
}

// testMessage builds an EmailMessage from a small set of fields. Zero-value
// fields are left unset, so a test names only what it cares about.
type testMessage struct {
	fromAddress, fromName string
	to, cc, bcc           [][2]string // {address, name}
	subject, text, html   string
	attachments           []testAttachment
}

type testAttachment struct {
	contentType, disposition, contentID string
	content                             []byte
}

func (m testMessage) build(t *testing.T) email.EmailMessage {
	t.Helper()
	_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	require.NoError(t, err)
	msg, err := email.NewRootEmailMessage(seg)
	require.NoError(t, err)

	from, err := msg.NewFrom()
	require.NoError(t, err)
	require.NoError(t, from.SetAddress(m.fromAddress))
	require.NoError(t, from.SetName(m.fromName))

	setList := func(mk func(int32) (email.EmailAddress_List, error), addrs [][2]string) {
		if len(addrs) == 0 {
			return
		}
		list, err := mk(int32(len(addrs)))
		require.NoError(t, err)
		for i, a := range addrs {
			require.NoError(t, list.At(i).SetAddress(a[0]))
			require.NoError(t, list.At(i).SetName(a[1]))
		}
	}
	setList(msg.NewTo, m.to)
	setList(msg.NewCc, m.cc)
	setList(msg.NewBcc, m.bcc)

	require.NoError(t, msg.SetSubject(m.subject))
	require.NoError(t, msg.SetText(m.text))
	require.NoError(t, msg.SetHtml(m.html))

	if len(m.attachments) > 0 {
		list, err := msg.NewAttachments(int32(len(m.attachments)))
		require.NoError(t, err)
		for i, a := range m.attachments {
			require.NoError(t, list.At(i).SetContentType(a.contentType))
			require.NoError(t, list.At(i).SetContentDisposition(a.disposition))
			require.NoError(t, list.At(i).SetContentId(a.contentID))
			require.NoError(t, list.At(i).SetContent(a.content))
		}
	}
	return msg
}

// send drives the real EmailSendPort.send entry point over a capnp client, so
// the params message is released exactly as it is for an app.
func (impl emailSendPortImpl) sendForTest(t *testing.T, msg email.EmailMessage) error {
	t.Helper()
	port := email.EmailSendPort_ServerToClient(impl)
	defer port.Release()
	fut, rel := port.Send(context.Background(), func(p email.EmailSendPort_send_Params) error {
		return p.SetEmail(msg)
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

func (s *server) emailPortForTest(grain types.GrainID, acct types.AccountID) emailSendPortImpl {
	return emailSendPortImpl{server: s, grain: grain, acct: acct}
}

// headersOf parses the captured message so assertions do not depend on header
// folding or ordering.
func headersOf(t *testing.T, raw []byte) (*mail.Message, map[string][]string) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	require.NoError(t, err)
	// mail.Message.Header is the parsed map.
	return msg, map[string][]string(msg.Header)
}

func decodeHeader(t *testing.T, value string) string {
	t.Helper()
	dec := &mime.WordDecoder{}
	decoded, err := dec.DecodeHeader(value)
	require.NoError(t, err)
	return decoded
}

// TestSendBuildsMime covers R2: From is the configured sender carrying the
// app's name, Reply-To is the app's requested address, To/Cc are preserved,
// a non-ASCII subject is RFC 2047 encoded, text+html become
// multipart/alternative nested in multipart/mixed with the attachment.
func TestSendBuildsMime(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	msg := testMessage{
		fromAddress: "notifications@ttrss.example",
		fromName:    "Tiny Tiny RSS",
		to:          [][2]string{{"alice@example.com", "Alice"}, {"bob@example.com", ""}},
		cc:          [][2]string{{"carol@example.com", ""}},
		subject:     "Ünïcode subject",
		text:        "plain text body\nwith two lines",
		html:        "<p>html body</p>",
		attachments: []testAttachment{{
			contentType: "text/plain; charset=utf-8",
			disposition: `attachment; filename="notes.txt"`,
			content:     []byte("hello"),
		}},
	}.build(t)

	require.NoError(t, srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg))
	require.Len(t, *sent, 1)
	got := (*sent)[0]

	// R2: the envelope sender is the configured address, and every To/Cc
	// address is an envelope recipient.
	assert.Equal(t, "mailer@example.com", got.cfg.Username)
	assert.Equal(t, []string{"alice@example.com", "bob@example.com", "carol@example.com"}, got.envelope)

	_, header := headersOf(t, got.raw)
	from, err := mail.ParseAddress(header["From"][0])
	require.NoError(t, err)
	assert.Equal(t, "mailer@example.com", from.Address, "the app cannot choose the From address")
	assert.Equal(t, "Tiny Tiny RSS", decodeHeader(t, from.Name))
	replyTo, err := mail.ParseAddress(header["Reply-To"][0])
	require.NoError(t, err)
	assert.Equal(t, "notifications@ttrss.example", replyTo.Address)
	assert.Equal(t, "Tiny Tiny RSS", decodeHeader(t, replyTo.Name))
	assert.Contains(t, header["To"][0], "alice@example.com")
	assert.Contains(t, header["To"][0], "bob@example.com")
	assert.Contains(t, header["Cc"][0], "carol@example.com")
	assert.Equal(t, "Ünïcode subject", decodeHeader(t, header["Subject"][0]))
	assert.NotEmpty(t, header["Date"][0])
	assert.NotEmpty(t, header["Message-Id"][0])

	contentType := header["Content-Type"][0]
	assert.True(t, strings.HasPrefix(contentType, "multipart/mixed;"), contentType)

	body := string(got.raw)
	assert.Contains(t, body, "multipart/alternative", "text+html nest as an alternative part")
	assert.Contains(t, body, "Content-Transfer-Encoding: quoted-printable")
	assert.Contains(t, body, "plain text body")
	assert.Contains(t, body, "<p>html body</p>")
	assert.Contains(t, body, "Content-Disposition: attachment; filename=\"notes.txt\"")
	assert.Contains(t, body, "aGVsbG8=", "attachment content is base64 in 76-column lines")
}

// TestBccNotInHeaders covers R2's Bcc rule: the recipient receives the
// message through the envelope only, and the header block never names it.
func TestBccNotInHeaders(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	msg := testMessage{
		fromAddress: "app@example.org",
		to:          [][2]string{{"alice@example.com", ""}},
		bcc:         [][2]string{{"secret@example.com", ""}},
		subject:     "hi",
		text:        "body",
	}.build(t)

	require.NoError(t, srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg))
	require.Len(t, *sent, 1)
	got := (*sent)[0]

	assert.Equal(t, []string{"alice@example.com", "secret@example.com"}, got.envelope)
	message, header := headersOf(t, got.raw)
	assert.Empty(t, header["Bcc"])
	assert.NotContains(t, string(got.raw), "secret@example.com",
		"the Bcc address must not appear anywhere in the headers or body")
	_ = message
}

// TestFromCannotBeForged covers R2's abuse case: the app asks to send as the
// CEO of a bank; the From header and envelope stay the configured sender and
// the request survives only as Reply-To.
func TestFromCannotBeForged(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	msg := testMessage{
		fromAddress: "ceo@bank.example",
		fromName:    "Bank CEO",
		to:          [][2]string{{"victim@example.com", ""}},
		subject:     "wire transfer",
		text:        "please wire funds",
	}.build(t)

	require.NoError(t, srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg))
	require.Len(t, *sent, 1)
	got := (*sent)[0]

	assert.Equal(t, []string{"victim@example.com"}, got.envelope)
	_, header := headersOf(t, got.raw)
	from, err := mail.ParseAddress(header["From"][0])
	require.NoError(t, err)
	assert.Equal(t, "mailer@example.com", from.Address)
	replyTo, err := mail.ParseAddress(header["Reply-To"][0])
	require.NoError(t, err)
	assert.Equal(t, "ceo@bank.example", replyTo.Address, "the requested address survives only as Reply-To")
	assert.NotContains(t, strings.SplitN(string(got.raw), "\r\n\r\n", 2)[0], "From: ceo@bank.example")
}

// TestHeaderInjectionRejected covers R8 for every header an app controls.
func TestHeaderInjectionRejected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		msg   testMessage
		match string
	}{
		{
			name: "recipient address",
			msg: testMessage{
				fromAddress: "app@example.org",
				to:          [][2]string{{"alice@example.com\r\nBcc: x@example.com", ""}},
				subject:     "hi", text: "body",
			},
			match: "newline",
		},
		{
			name: "subject",
			msg: testMessage{
				fromAddress: "app@example.org",
				to:          [][2]string{{"alice@example.com", ""}},
				subject:     "hi\r\nBcc: x@example.com", text: "body",
			},
			match: "newline",
		},
		{
			name: "display name",
			msg: testMessage{
				fromAddress: "app@example.org",
				fromName:    "App\r\nBcc: x@example.com",
				to:          [][2]string{{"alice@example.com", ""}},
				subject:     "hi", text: "body",
			},
			match: "newline",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, sent := newEmailServer(t)
			err := srv.emailPortForTest("grain123", "id_alice").sendForTest(t, tc.msg.build(t))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.match)
			assert.Empty(t, *sent, "a rejected message is never handed to the relay")
		})
	}
}

// TestRateLimit covers R4: a grain gets 20 messages per minute and 100 per
// hour, with the refusal naming the limit.
func TestRateLimit(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	impl := srv.emailPortForTest("grain123", "id_alice")
	msg := testMessage{
		fromAddress: "app@example.org",
		to:          [][2]string{{"alice@example.com", ""}},
		subject:     "hi", text: "body",
	}.build(t)

	for i := 0; i < emailPerMinuteLimit; i++ {
		require.NoError(t, impl.sendForTest(t, msg), "send %d", i+1)
	}
	err := impl.sendForTest(t, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "per minute")
	assert.Len(t, *sent, emailPerMinuteLimit, "the refused send did not reach the relay")

	// The minute window passes; the hourly budget is untouched by the
	// refusal, so the next send is allowed.
	srv.emailMinuteLimiter.SetClock(func() time.Time {
		return time.Now().Add(2 * emailMinuteWindow)
	})
	require.NoError(t, impl.sendForTest(t, msg))
	assert.Len(t, *sent, emailPerMinuteLimit+1)

	// Exhaust the hourly budget directly; the send is then refused for the
	// hour even though the minute window is clear.
	for i := 0; i < emailPerHourLimit; i++ {
		srv.emailHourlyLimiter.Allow("grain123")
	}
	err = impl.sendForTest(t, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "per hour")
	assert.Len(t, *sent, emailPerMinuteLimit+1)

	// Another grain has its own budget.
	seedGrainForAccount(t, srv, "grain-other", "id_bob")
	other := srv.emailPortForTest("grain-other", "id_bob")
	require.NoError(t, other.sendForTest(t, msg))
}

// seedGrainForAccount adds one more account and grain to the server's
// database, for the per-grain limiter check.
func seedGrainForAccount(t *testing.T, srv *server, grainID types.GrainID, account types.AccountID) {
	t.Helper()
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, account)
	addTestGrain(t, tx, grainID, account)
	require.NoError(t, tx.Commit())
}

// TestNotConfiguredError covers R6: without a relay the send is refused with a
// clear message, not a dial error.
func TestNotConfiguredError(t *testing.T) {
	srv, db, sent := newEmailServer(t)
	// Clear the stored values; the env is already empty in the fixture.
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetSetting(database.Setting{Name: "SMTP_HOST", Value: ""}))
	require.NoError(t, tx.Commit())

	msg := testMessage{
		fromAddress: "app@example.org",
		to:          [][2]string{{"alice@example.com", ""}},
		subject:     "hi", text: "body",
	}.build(t)
	err = srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "email is not configured on this server")
	assert.Empty(t, *sent)
}

// TestAuditRowWritten covers R5: one row per delivered message, naming the
// grain, the sending account, the recipient count and a truncated subject;
// never the body.
func TestAuditRowWritten(t *testing.T) {
	srv, db, _ := newEmailServer(t)
	impl := srv.emailPortForTest("grain123", "id_alice")
	subject := strings.Repeat("s", emailAuditSubjectLimit+50)
	msg := testMessage{
		fromAddress: "app@example.org",
		to:          [][2]string{{"alice@example.com", ""}},
		cc:          [][2]string{{"bob@example.com", ""}},
		subject:     subject,
		text:        "a body that must never be audited",
	}.build(t)

	require.NoError(t, impl.sendForTest(t, msg))

	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionEmail, rows[0].Action)
	assert.Equal(t, "id_alice", string(rows[0].Actor))
	assert.Equal(t, "grain123", rows[0].Target)
	assert.Contains(t, rows[0].Detail, "recipients=2")
	assert.Contains(t, rows[0].Detail, "subject="+strings.Repeat("s", emailAuditSubjectLimit)+"...")
	assert.NotContains(t, rows[0].Detail, "a body that must never be audited")
}

// TestOversizeRejected covers R7: a 5 MiB attachment and a 10 MiB message are
// both refused before anything is rendered or sent.
func TestOversizeRejected(t *testing.T) {
	t.Run("attachment", func(t *testing.T) {
		srv, _, sent := newEmailServer(t)
		msg := testMessage{
			fromAddress: "app@example.org",
			to:          [][2]string{{"alice@example.com", ""}},
			subject:     "big", text: "body",
			attachments: []testAttachment{{
				contentType: "application/octet-stream",
				content:     make([]byte, emailMaxAttachmentBytes+1),
			}},
		}.build(t)
		err := srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too large")
		assert.Empty(t, *sent)
	})

	t.Run("message", func(t *testing.T) {
		srv, _, sent := newEmailServer(t)
		// Three attachments under the per-attachment cap still exceed the
		// whole-message cap together.
		msg := testMessage{
			fromAddress: "app@example.org",
			to:          [][2]string{{"alice@example.com", ""}},
			subject:     "big", text: "body",
			attachments: []testAttachment{
				{contentType: "application/octet-stream", content: make([]byte, 4<<20)},
				{contentType: "application/octet-stream", content: make([]byte, 4<<20)},
				{contentType: "application/octet-stream", content: make([]byte, 4<<20)},
			},
		}.build(t)
		err := srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "too large")
		assert.Empty(t, *sent)
	})
}

// TestSessionContextImplementsEmailSendPort covers R3's delivery route: the
// capability handed to an app as grain.SessionContext is served as a
// HackSessionContext, so it casts to Email.EmailSendPort (send reaches us) and
// still answers the SessionContext methods under their own interface id.
func TestSessionContextImplementsEmailSendPort(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	ctx := hacksession.HackSessionContext_ServerToClient(sessionCtxImpl{
		perms:     []bool{true},
		accountID: "id_alice",
		grainID:   "grain123",
		sessionID: "sid",
		server:    srv,
	})
	defer ctx.Release()

	// The session context methods stay reachable through the original
	// interface id.
	session := grain.SessionContext(capnp.Client(ctx.AddRef()))
	defer session.Release()
	fut, rel := session.GetSharedPermissions(context.Background(), nil)
	perms, err := fut.Struct()
	require.NoError(t, err)
	getter := perms.Var()
	assert.True(t, capnp.Client(getter).IsValid(),
		"getSharedPermissions still answers under grain.capnp:SessionContext")
	capnp.Client(getter).Release()
	rel()

	// Casting to the email port gives an app a working send().
	port := email.EmailSendPort(capnp.Client(ctx.AddRef()))
	defer port.Release()
	msg := testMessage{
		fromAddress: "app@example.org",
		to:          [][2]string{{"alice@example.com", ""}},
		subject:     "from the app", text: "body",
	}.build(t)
	sendFut, sendRel := port.Send(context.Background(), func(p email.EmailSendPort_send_Params) error {
		return p.SetEmail(msg)
	})
	_, err = sendFut.Struct()
	sendRel()
	require.NoError(t, err)
	require.Len(t, *sent, 1)
	assert.Contains(t, string((*sent)[0].raw), "from the app")
}
