package servermain

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/email"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Email sending from apps (M4-07).
//
// An app gets an EmailSendPort by downcasting the SessionContext it is handed
// in UiView.newSession() to hack-session.capnp's HackSessionContext, which
// extends Grain.SessionContext and Email.EmailSendPort. Every web session's
// SessionContext is served as a HackSessionContext (server.getWebSession), so
// an app can call send() on it directly, exactly as upstream Sandstorm allows.
// This is the pre-powerbox route the hack-session schema exists for; there is
// no per-grain grant (see doc/powerbox.md), but the port takes nothing from
// the caller beyond its session: it forces the sender, caps the volume per
// grain, and writes an audit row for every message.
//
// Apps that save the capability instead get it from a later step: persistence
// needs a sturdyref, which M4-03a's save() provides for AppPersistent
// capabilities, not for an EmailSendPort.

const (
	// emailMaxMessageBytes and emailMaxAttachmentBytes are R7's limits. They
	// are checked before the MIME message is built, because a 5 MiB
	// attachment is copied several times on the way out (capnp message,
	// attachment slice, base64 output).
	emailMaxMessageBytes    = 10 << 20
	emailMaxAttachmentBytes = 5 << 20

	// emailPerMinuteLimit, emailPerHourLimit: R4's per-grain send limits.
	// Counters live in memory and reset on restart, by design: the limit is a
	// spam speed bump, not billing.
	emailPerMinuteLimit = 20
	emailPerHourLimit   = 100
	emailPerMinute      = time.Minute
	emailPerHour        = time.Hour

	// emailAuditSubjectLimit caps the subject an audit row carries (R5).
	emailAuditSubjectLimit = 100
)

// auditActionEmail is the auditLog.action value for one app-sent message.
const auditActionEmail = "email.send"

// emailSendPortImpl serves one grain session's EmailSendPort. The port is
// bound to the grain and the account of the session that called send, so a
// message is always attributable even though apps never name either.
type emailSendPortImpl struct {
	server *server
	grain  types.GrainID
	acct   types.AccountID
}

// outgoingAddress is one parsed address with the display name it arrived with.
type outgoingAddress struct {
	name    string
	address string
}

func (a outgoingAddress) String() string {
	return (&mail.Address{Name: a.name, Address: a.address}).String()
}

// outgoingAttachment is one attachment copied out of the caller's message.
type outgoingAttachment struct {
	contentType string
	disposition string
	contentID   string
	content     []byte
}

// outgoingEmail is a fully copied and validated EmailMessage. Nothing in it
// points into the capnp message the app sent.
type outgoingEmail struct {
	fromName    string
	replyTo     *outgoingAddress
	to, cc, bcc []outgoingAddress
	subject     string
	text, html  string
	date        time.Time
	messageID   string
	references  []string
	inReplyTo   []string
	attachments []outgoingAttachment
}

// recipientCount is the number of envelope recipients, Bcc included.
func (m outgoingEmail) recipientCount() int {
	return len(m.to) + len(m.cc) + len(m.bcc)
}

// Send implements EmailSendPort.send: it validates the message, applies R7's
// size limits and R4's rate limits, renders the MIME message with the From
// header forced to the configured sender (R2), delivers it through the relay,
// and records an audit row (R5).
func (e emailSendPortImpl) Send(ctx context.Context, p email.EmailSendPort_send) error {
	if e.server == nil {
		return exc.New(exc.Failed, "EmailSendPort.send",
			"this session has no server to send email through")
	}
	// R5: demo mode disables all email sending (no SMTP abuse on a public
	// resettable instance).
	if e.server.demoModeEnabled() {
		return exc.New(exc.Failed, "EmailSendPort.send",
			"email sending is disabled in demo mode")
	}
	raw, err := p.Args().Email()
	if err != nil {
		return exc.WrapError("EmailSendPort.send", err)
	}
	if !capnp.Struct(raw).IsValid() {
		return exc.New(exc.Failed, "EmailSendPort.send", "no message to send")
	}
	msg, err := readEmailMessage(raw)
	if err != nil {
		return exc.New(exc.Failed, "EmailSendPort.send", err.Error())
	}

	// R6: an unconfigured relay is a clear refusal, not a dial error.
	cfg := SMTPConfigFromSettings(e.server.settings)
	if !cfg.Configured() {
		return exc.New(exc.Failed, "EmailSendPort.send",
			"email is not configured on this server")
	}

	// R4: per-grain limits. Both windows are checked before anything is
	// built or sent; a rejected send still counts as an attempt, which is
	// what stops a retry loop from spending the relay's attention.
	grain := string(e.grain)
	if !e.server.emailMinuteLimiter.Allow(grain) {
		return exc.New(exc.Failed, "EmailSendPort.send",
			fmt.Sprintf("this grain is sending email too quickly (at most %d per minute); try again in a minute", emailPerMinuteLimit))
	}
	if !e.server.emailHourlyLimiter.Allow(grain) {
		return exc.New(exc.Failed, "EmailSendPort.send",
			fmt.Sprintf("this grain has reached its hourly email limit (at most %d per hour); try again later", emailPerHourLimit))
	}

	// R2/R8: render the message. Any header-injection or invalid-address
	// error surfaced above; the builder only assembles what validation
	// already accepted.
	rawBytes, envelope, err := buildEmailMIME(cfg.Username, msg)
	if err != nil {
		return exc.New(exc.Failed, "EmailSendPort.send", err.Error())
	}

	send := e.server.smtpSend
	if send == nil {
		send = func(c SMTPConfig, to []string, b []byte) error {
			return c.SendMailContext(ctx, to, b)
		}
	}
	if err := send(cfg, envelope, rawBytes); err != nil {
		e.server.log.Error("email: relay rejected an app message",
			"grain", grain, "error", err)
		return exc.New(exc.Failed, "EmailSendPort.send",
			"the mail server rejected the message: "+err.Error())
	}

	// R5: the row is written after a successful delivery, so the audit trail
	// lists messages that went out. A failed audit insert is logged and does
	// not fail the app's call: the mail is already gone.
	e.audit(msg)
	return nil
}

// HintAddress implements EmailSendPort.hintAddress. The port is not bound to a
// single address in this release: an app sends as the server's configured
// sender, so there is nothing to rebind and the hint is accepted and
// discarded. (The schema makes implementing this optional.)
func (e emailSendPortImpl) HintAddress(context.Context, email.EmailSendPort_hintAddress) error {
	return nil
}

// audit records one send: actor, grain, recipient count and a folded,
// truncated subject. The body is never audited (R5).
func (e emailSendPortImpl) audit(msg outgoingEmail) {
	detail := fmt.Sprintf("recipients=%d subject=%s",
		msg.recipientCount(),
		truncateString(foldLine(msg.subject), emailAuditSubjectLimit))
	tx, err := e.server.db.Begin()
	if err != nil {
		e.server.log.Error("email: beginning audit transaction", "error", err)
		return
	}
	defer tx.Rollback()
	if err := e.server.writeAudit(tx, e.acct, auditActionEmail, string(e.grain), detail); err != nil {
		e.server.log.Error("email: writing audit row", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		e.server.log.Error("email: committing audit row", "error", err)
	}
}

// truncateString shortens s to at most n runes, marking the cut with an
// ellipsis. Rune-aware so a truncated subject is never invalid UTF-8.
func truncateString(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i] + "..."
		}
		count++
	}
	return s
}

// readEmailMessage copies and validates an app's EmailMessage.
func readEmailMessage(src email.EmailMessage) (outgoingEmail, error) {
	var (
		msg outgoingEmail
		err error
	)

	from, err := src.From()
	if err != nil {
		return outgoingEmail{}, fmt.Errorf("from: %v", err)
	}
	fromAddr, err := readEmailAddress(from, "from")
	if err != nil {
		return outgoingEmail{}, err
	}
	msg.fromName = fromAddr.name
	// R2: the envelope and header sender is always the configured address.
	// The app's requested address is only a Reply-To, and only when it is a
	// valid address (which readEmailAddress already enforced).
	if fromAddr.address != "" {
		reply := fromAddr
		msg.replyTo = &reply
	}

	if msg.to, err = readAddressList(src, "to"); err != nil {
		return outgoingEmail{}, err
	}
	if msg.cc, err = readAddressList(src, "cc"); err != nil {
		return outgoingEmail{}, err
	}
	if msg.bcc, err = readAddressList(src, "bcc"); err != nil {
		return outgoingEmail{}, err
	}
	if len(msg.to)+len(msg.cc)+len(msg.bcc) == 0 {
		return outgoingEmail{}, fmt.Errorf("the message has no recipients")
	}

	if msg.subject, err = src.Subject(); err != nil {
		return outgoingEmail{}, fmt.Errorf("subject: %v", err)
	}
	if hasNewline(msg.subject) {
		return outgoingEmail{}, fmt.Errorf("subject: a subject must not contain a newline")
	}
	if msg.text, err = src.Text(); err != nil {
		return outgoingEmail{}, fmt.Errorf("text: %v", err)
	}
	if msg.html, err = src.Html(); err != nil {
		return outgoingEmail{}, fmt.Errorf("html: %v", err)
	}
	if msg.text == "" && msg.html == "" {
		return outgoingEmail{}, fmt.Errorf("the message has no text or html body")
	}

	if msg.messageID, err = src.MessageId(); err != nil {
		return outgoingEmail{}, fmt.Errorf("messageId: %v", err)
	}
	if hasNewline(msg.messageID) {
		return outgoingEmail{}, fmt.Errorf("messageId: must not contain a newline")
	}
	if msg.references, err = readTextList(src.References, "references"); err != nil {
		return outgoingEmail{}, err
	}
	if msg.inReplyTo, err = readTextList(src.InReplyTo, "inReplyTo"); err != nil {
		return outgoingEmail{}, err
	}

	if ns := src.Date(); ns > 0 {
		msg.date = time.Unix(0, ns)
	}

	attachments, err := src.Attachments()
	if err != nil {
		return outgoingEmail{}, fmt.Errorf("attachments: %v", err)
	}
	total := int64(len(msg.text) + len(msg.html))
	for i := 0; i < attachments.Len(); i++ {
		src := attachments.At(i)
		att, err := readAttachment(src, i)
		if err != nil {
			return outgoingEmail{}, err
		}
		total += int64(len(att.content))
		msg.attachments = append(msg.attachments, att)
	}

	// R7. Checked here so nothing is rendered or encoded for a message that
	// cannot be sent; the MIME builder adds a small, bounded amount of
	// overhead on top of this.
	if total > emailMaxMessageBytes {
		return outgoingEmail{}, fmt.Errorf(
			"the message is too large: %d bytes exceeds the %d byte limit",
			total, emailMaxMessageBytes)
	}
	return msg, nil
}

// readAddressList copies one address list field.
func readAddressList(src email.EmailMessage, field string) ([]outgoingAddress, error) {
	var (
		list email.EmailAddress_List
		err  error
	)
	switch field {
	case "to":
		list, err = src.To()
	case "cc":
		list, err = src.Cc()
	case "bcc":
		list, err = src.Bcc()
	default:
		panic("readAddressList: unknown field " + field)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v", field, err)
	}
	out := make([]outgoingAddress, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		addr, err := readEmailAddress(list.At(i), field)
		if err != nil {
			return nil, err
		}
		out = append(out, addr)
	}
	return out, nil
}

// readEmailAddress validates one EmailAddress. R8: any address or display name
// containing a CR/LF is refused, because it would let an app inject headers.
func readEmailAddress(src email.EmailAddress, field string) (outgoingAddress, error) {
	address, err := src.Address()
	if err != nil {
		return outgoingAddress{}, fmt.Errorf("%s: %v", field, err)
	}
	name, err := src.Name()
	if err != nil {
		return outgoingAddress{}, fmt.Errorf("%s: %v", field, err)
	}
	address = strings.TrimSpace(address)
	name = strings.TrimSpace(name)
	if hasNewline(address) || hasNewline(name) {
		return outgoingAddress{}, fmt.Errorf("%s: an address must not contain a newline", field)
	}
	if address == "" {
		return outgoingAddress{}, fmt.Errorf("%s: the address is empty", field)
	}
	parsed, err := mail.ParseAddress(address)
	if err != nil {
		return outgoingAddress{}, fmt.Errorf("%s: %q is not a valid address", field, address)
	}
	return outgoingAddress{name: name, address: parsed.Address}, nil
}

// readTextList copies a list of header values, refusing CR/LF in any of them.
func readTextList(get func() (capnp.TextList, error), field string) ([]string, error) {
	list, err := get()
	if err != nil {
		return nil, fmt.Errorf("%s: %v", field, err)
	}
	out := make([]string, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		v, err := list.At(i)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", field, err)
		}
		if hasNewline(v) {
			return nil, fmt.Errorf("%s: a value must not contain a newline", field)
		}
		out = append(out, v)
	}
	return out, nil
}

// readAttachment copies and validates one attachment, enforcing R7's per-
// attachment limit.
func readAttachment(src email.EmailAttachment, index int) (outgoingAttachment, error) {
	contentType, err := src.ContentType()
	if err != nil {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentType: %v", index, err)
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if hasNewline(contentType) {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentType must not contain a newline", index)
	}
	if _, _, err := mime.ParseMediaType(contentType); err != nil {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: %q is not a valid content type", index, contentType)
	}
	disposition, err := src.ContentDisposition()
	if err != nil {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentDisposition: %v", index, err)
	}
	if hasNewline(disposition) {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentDisposition must not contain a newline", index)
	}
	contentID, err := src.ContentId()
	if err != nil {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentId: %v", index, err)
	}
	if hasNewline(contentID) {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: contentId must not contain a newline", index)
	}
	content, err := src.Content()
	if err != nil {
		return outgoingAttachment{}, fmt.Errorf("attachment %d: content: %v", index, err)
	}
	if len(content) > emailMaxAttachmentBytes {
		return outgoingAttachment{}, fmt.Errorf(
			"attachment %d is too large: %d bytes exceeds the %d byte limit",
			index, len(content), emailMaxAttachmentBytes)
	}
	return outgoingAttachment{
		contentType: contentType,
		disposition: strings.TrimSpace(disposition),
		contentID:   strings.TrimSpace(contentID),
		content:     append([]byte(nil), content...),
	}, nil
}

// hasNewline reports whether s contains a CR or LF. Any of them would let an
// app inject a header.
func hasNewline(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

// buildEmailMIME renders msg into a complete RFC 5322 message and returns it
// with the envelope recipients (To + Cc + Bcc; Bcc never appears in a header).
// sender is the configured SMTP_USERNAME and is always the From, with the
// app's requested name kept as its display name (R2).
func buildEmailMIME(sender string, msg outgoingEmail) ([]byte, []string, error) {
	envelope := make([]string, 0, msg.recipientCount())
	for _, list := range [][]outgoingAddress{msg.to, msg.cc, msg.bcc} {
		for _, a := range list {
			envelope = append(envelope, a.address)
		}
	}

	body, contentType, encoding, err := buildEmailBody(msg)
	if err != nil {
		return nil, nil, err
	}

	var b bytes.Buffer
	writeHeader(&b, "From", outgoingAddress{name: msg.fromName, address: sender}.String())
	if msg.replyTo != nil {
		writeHeader(&b, "Reply-To", msg.replyTo.String())
	}
	writeHeader(&b, "To", addressHeader(msg.to))
	if len(msg.cc) > 0 {
		writeHeader(&b, "Cc", addressHeader(msg.cc))
	}
	// No Bcc header: the recipients travel in the envelope only.
	writeHeader(&b, "Subject", encodeSubject(msg.subject))
	date := msg.date
	if date.IsZero() {
		date = time.Now()
	}
	writeHeader(&b, "Date", date.Format(time.RFC1123Z))
	messageID := msg.messageID
	if messageID == "" {
		messageID = generateMessageID(sender)
	}
	writeHeader(&b, "Message-Id", messageID)
	if len(msg.references) > 0 {
		writeHeader(&b, "References", strings.Join(msg.references, " "))
	}
	if len(msg.inReplyTo) > 0 {
		writeHeader(&b, "In-Reply-To", strings.Join(msg.inReplyTo, " "))
	}
	writeHeader(&b, "MIME-Version", "1.0")
	writeHeader(&b, "Content-Type", contentType)
	if encoding != "" {
		writeHeader(&b, "Content-Transfer-Encoding", encoding)
	}
	b.WriteString("\r\n")
	b.Write(body)
	return b.Bytes(), envelope, nil
}

// buildEmailBody renders the body of the message and returns its Content-Type,
// its Content-Transfer-Encoding (empty when the content type nests further
// parts), and the bytes.
func buildEmailBody(msg outgoingEmail) ([]byte, string, string, error) {
	var (
		inner     []byte
		innerType string
		innerEnc  string
		err       error
	)
	switch {
	case msg.text != "" && msg.html != "":
		inner, innerType, innerEnc, err = buildAlternativeBody(msg)
	case msg.html != "":
		inner, err = quotedPrintable(msg.html)
		innerType, innerEnc = "text/html; charset=utf-8", "quoted-printable"
	default:
		inner, err = quotedPrintable(msg.text)
		innerType, innerEnc = "text/plain; charset=utf-8", "quoted-printable"
	}
	if err != nil {
		return nil, "", "", err
	}
	if len(msg.attachments) == 0 {
		return inner, innerType, innerEnc, nil
	}

	// R2: attachments are multipart/mixed with the body as a nested part.
	boundary := newMIMEBoundary()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.SetBoundary(boundary); err != nil {
		return nil, "", "", err
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Type", innerType)
	if innerEnc != "" {
		header.Set("Content-Transfer-Encoding", innerEnc)
	}
	part, err := mw.CreatePart(header)
	if err != nil {
		return nil, "", "", err
	}
	if _, err := part.Write(inner); err != nil {
		return nil, "", "", err
	}
	for _, att := range msg.attachments {
		header := textproto.MIMEHeader{}
		header.Set("Content-Type", att.contentType)
		if att.disposition != "" {
			header.Set("Content-Disposition", att.disposition)
		}
		if att.contentID != "" {
			header.Set("Content-Id", att.contentID)
		}
		header.Set("Content-Transfer-Encoding", "base64")
		part, err := mw.CreatePart(header)
		if err != nil {
			return nil, "", "", err
		}
		if err := writeBase64(part, att.content); err != nil {
			return nil, "", "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", "", err
	}
	return buf.Bytes(), "multipart/mixed; boundary=" + boundary, "", nil
}

// buildAlternativeBody renders text and html as one multipart/alternative.
func buildAlternativeBody(msg outgoingEmail) ([]byte, string, string, error) {
	boundary := newMIMEBoundary()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.SetBoundary(boundary); err != nil {
		return nil, "", "", err
	}
	for _, part := range []struct {
		contentType string
		body        string
	}{
		{"text/plain; charset=utf-8", msg.text},
		{"text/html; charset=utf-8", msg.html},
	} {
		header := textproto.MIMEHeader{}
		header.Set("Content-Type", part.contentType)
		header.Set("Content-Transfer-Encoding", "quoted-printable")
		w, err := mw.CreatePart(header)
		if err != nil {
			return nil, "", "", err
		}
		qp := quotedprintable.NewWriter(w)
		if _, err := qp.Write([]byte(part.body)); err != nil {
			return nil, "", "", err
		}
		if err := qp.Close(); err != nil {
			return nil, "", "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", "", err
	}
	return buf.Bytes(), "multipart/alternative; boundary=" + boundary, "", nil
}

// quotedPrintable encodes one body part.
func quotedPrintable(body string) ([]byte, error) {
	var buf bytes.Buffer
	qp := quotedprintable.NewWriter(&buf)
	if _, err := qp.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeHeader writes one CRLF-terminated header line.
func writeHeader(b *bytes.Buffer, name, value string) {
	b.WriteString(name)
	b.WriteString(": ")
	b.WriteString(value)
	b.WriteString("\r\n")
}

// addressHeader renders an address list for a To/Cc header.
func addressHeader(list []outgoingAddress) string {
	parts := make([]string, len(list))
	for i, a := range list {
		parts[i] = a.String()
	}
	return strings.Join(parts, ", ")
}

// encodeSubject RFC 2047-encodes a subject that is not plain ASCII. An ASCII
// subject is passed through unchanged, which is what most mail clients
// expect.
func encodeSubject(subject string) string {
	for _, r := range subject {
		if r > 0x7f {
			return mime.BEncoding.Encode("utf-8", subject)
		}
	}
	return subject
}

// generateMessageID mints a Message-Id for a message that did not carry one.
// The domain is the sender's, so it looks like mail from that system.
func generateMessageID(sender string) string {
	domain := "tempest.invalid"
	if _, d, ok := strings.Cut(sender, "@"); ok && d != "" {
		domain = d
	}
	return fmt.Sprintf("<%s@%s>", tokenutil.Gen128Base64(), domain)
}

// newMIMEBoundary returns a boundary value. It is derived from 128 random bits,
// so two messages cannot collide.
func newMIMEBoundary() string {
	return "=_tempest_" + tokenutil.Gen128Base64()
}

// writeBase64 writes data base64-encoded in RFC 2045's 76-character lines.
// encoding/base64's streaming encoder does not wrap lines, and MIME requires
// the wrapping.
func writeBase64(w io.Writer, data []byte) error {
	const line = 76
	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > line {
		if _, err := io.WriteString(w, encoded[:line]+"\r\n"); err != nil {
			return err
		}
		encoded = encoded[line:]
	}
	if encoded != "" {
		if _, err := io.WriteString(w, encoded+"\r\n"); err != nil {
			return err
		}
	}
	return nil
}

// Send implements EmailSendPort.send on the session context, so an app can
// downcast it to EmailSendPort (or HackSessionContext) and send mail.
func (c sessionCtxImpl) Send(ctx context.Context, p email.EmailSendPort_send) error {
	return emailSendPortImpl{
		server: c.server,
		grain:  c.grainID,
		acct:   c.accountID,
	}.Send(ctx, p)
}

// HintAddress implements EmailSendPort.hintAddress on the session context.
func (c sessionCtxImpl) HintAddress(ctx context.Context, p email.EmailSendPort_hintAddress) error {
	return emailSendPortImpl{
		server: c.server,
		grain:  c.grainID,
		acct:   c.accountID,
	}.HintAddress(ctx, p)
}

// GetUserAddress implements HackSessionContext.getUserAddress: the grain
// owner's primary verified email address and display name. It returns an
// empty address when the owner has no verified email credential (a dev or
// OAuth-only account), which is what the app sees rather than an error.
func (c sessionCtxImpl) GetUserAddress(ctx context.Context, p hacksession.HackSessionContext_getUserAddress) error {
	addr, err := p.AllocResults()
	if err != nil {
		return err
	}
	if c.server == nil {
		return nil
	}

	var (
		owner types.AccountID
		name  string
		first string
	)
	tx, err := c.server.db.Begin()
	if err != nil {
		return exc.WrapError("HackSessionContext.getUserAddress", err)
	}
	defer tx.Rollback()
	if owner, err = tx.GrainOwner(c.grainID); err != nil {
		return exc.WrapError("HackSessionContext.getUserAddress", err)
	}
	if owner != "" {
		if emails, err := tx.AccountLoginEmails(owner); err == nil && len(emails) > 0 {
			first = emails[0]
		}
		if profile, err := tx.AccountProfile(owner); err == nil {
			name = displayNameOf(profile)
		}
	}
	if err := addr.SetAddress(first); err != nil {
		return exc.WrapError("HackSessionContext.getUserAddress", err)
	}
	return exc.WrapError("HackSessionContext.getUserAddress", addr.SetName(name))
}

// GetPublicId implements HackSessionContext.getPublicId. Public grain IDs and
// per-grain web publishing arrive with M6-02; until then the method is
// explicitly unimplemented rather than returning a made-up hostname.
func (c sessionCtxImpl) GetPublicId(context.Context, hacksession.HackSessionContext_getPublicId) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.getPublicId",
		"public grain IDs and web publishing arrive in M6-02")
}

// The session context is served as a HackSessionContext (see the top of this
// file), and the schema's obsolete methods are part of that interface. Each
// reports its removal, matching the upstream wording, rather than silently
// succeeding.

func (c sessionCtxImpl) ObsoleteHttpGet(context.Context, hacksession.HackSessionContext_obsoleteHttpGet) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteHttpGet",
		"httpGet() has been removed; use the powerbox instead")
}

func (c sessionCtxImpl) ObsoleteGetUiViewForEndpoint(context.Context, hacksession.HackSessionContext_obsoleteGetUiViewForEndpoint) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteGetUiViewForEndpoint",
		"getUiViewForEndpoint() has been removed; use the powerbox instead")
}

func (c sessionCtxImpl) ObsoleteGenerateApiToken(context.Context, hacksession.HackSessionContext_obsoleteGenerateApiToken) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteGenerateApiToken",
		"generateApiToken() has been removed; API tokens arrive in M6-03a")
}

func (c sessionCtxImpl) ObsoleteListApiTokens(context.Context, hacksession.HackSessionContext_obsoleteListApiTokens) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteListApiTokens",
		"listApiTokens() has been removed; API tokens arrive in M6-03a")
}

func (c sessionCtxImpl) ObsoleteRevokeApiToken(context.Context, hacksession.HackSessionContext_obsoleteRevokeApiToken) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteRevokeApiToken",
		"revokeApiToken() has been removed; API tokens arrive in M6-03a")
}

func (c sessionCtxImpl) ObsoleteGetIpNetwork(context.Context, hacksession.HackSessionContext_obsoleteGetIpNetwork) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteGetIpNetwork",
		"getIpNetwork() has been removed; network capabilities arrive in M4-09")
}

func (c sessionCtxImpl) ObsoleteGetIpInterface(context.Context, hacksession.HackSessionContext_obsoleteGetIpInterface) error {
	return exc.New(exc.Unimplemented, "HackSessionContext.obsoleteGetIpInterface",
		"getIpInterface() has been removed; network capabilities arrive in M4-09")
}
