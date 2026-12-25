package mail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"
)

// Inbound message limits (M17-05 R3). They are enforced before any large
// allocation by the SMTP layer and again by the parser.
const (
	InboundMaxMessageBytes = 25 << 20 // 25 MiB
	InboundMaxRecipients   = 100
	InboundMaxSessions     = 5

	maxMIMEDepth       = 16
	maxMIMEParts       = 1000
	maxMIMEDecodedSize = 32 << 20
)

// Address is one RFC 5322 mailbox (display name plus bare address).
type Address struct {
	Name    string
	Address string
}

// Attachment is one non-body MIME part. Content is the transfer-decoded bytes.
type Attachment struct {
	ContentType        string
	ContentDisposition string
	ContentID          string
	Content            []byte
}

// ParsedMessage is the parsed, attacker-controlled message shape shared by the
// storage metadata, the activity notification and the HackEmailSession
// delivery. Every string is untrusted text: never render it as HTML or echo
// it unescaped.
type ParsedMessage struct {
	// Sender is the SMTP envelope sender (MAIL FROM), not a header.
	Sender    string
	MessageID string
	Subject   string
	Date      time.Time

	From    Address
	ReplyTo Address
	To      []Address
	Cc      []Address
	Bcc     []Address

	References []string
	InReplyTo  []string

	Text        string
	HTML        string
	Attachments []Attachment
}

// envelopeSender normalizes an SMTP MAIL FROM path to a bare mailbox address.
// An empty sender is allowed (a bounce).
func envelopeSender(raw string) (Address, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "<>" {
		return Address{}, nil
	}
	raw = strings.Trim(raw, "<>")
	list, err := mail.ParseAddressList(raw)
	if err != nil {
		return Address{}, fmt.Errorf("invalid envelope sender: %w", err)
	}
	if len(list) == 0 {
		return Address{}, nil
	}
	return Address{Name: list[0].Name, Address: list[0].Address}, nil
}

// ParseMessage parses raw (the DATA payload) with RFC 5322 headers and a MIME
// walker. It supports address groups and undisclosed-recipients through
// net/mail, decodes quoted-printable/base64 bodies, and rejects malformed or
// nested-beyond-limit structures instead of guessing.
func ParseMessage(raw []byte, rawSender string) (ParsedMessage, error) {
	sender, err := envelopeSender(rawSender)
	if err != nil {
		return ParsedMessage{}, err
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ParsedMessage{}, fmt.Errorf("malformed message headers: %w", err)
	}
	out := ParsedMessage{Sender: sender.Address}

	out.MessageID = firstHeader(msg.Header, "Message-Id")
	out.Subject = decodeHeader(msg.Header.Get("Subject"))
	if date := strings.TrimSpace(msg.Header.Get("Date")); date != "" {
		if t, err := mail.ParseDate(date); err == nil {
			out.Date = t
		}
	}
	if out.From, err = firstAddress(msg.Header, "From"); err != nil {
		return ParsedMessage{}, err
	}
	if out.ReplyTo, err = firstAddress(msg.Header, "Reply-To"); err != nil {
		return ParsedMessage{}, err
	}
	if out.To, err = addressList(msg.Header, "To"); err != nil {
		return ParsedMessage{}, err
	}
	if out.Cc, err = addressList(msg.Header, "Cc"); err != nil {
		return ParsedMessage{}, err
	}
	if out.Bcc, err = addressList(msg.Header, "Bcc"); err != nil {
		return ParsedMessage{}, err
	}
	out.References = messageIDList(msg.Header.Get("References"))
	out.InReplyTo = messageIDList(msg.Header.Get("In-Reply-To"))

	p := &mimeWalker{maxTotal: maxMIMEDecodedSize}
	if err := p.walk(textproto.MIMEHeader(msg.Header), msg.Body, 0); err != nil {
		return ParsedMessage{}, err
	}
	out.Text = p.text.String()
	out.HTML = p.html.String()
	out.Attachments = p.attachments
	return out, nil
}

func firstHeader(header mail.Header, key string) string {
	return decodeHeader(strings.TrimSpace(header.Get(key)))
}

// decodeHeader decodes RFC 2047 encoded words. On a decoding error it returns
// the raw value: the header is untrusted either way and is stored as text.
func decodeHeader(v string) string {
	if v == "" {
		return ""
	}
	dec := new(mime.WordDecoder)
	if out, err := dec.DecodeHeader(v); err == nil {
		return out
	}
	return v
}

func addressList(header mail.Header, key string) ([]Address, error) {
	if strings.TrimSpace(header.Get(key)) == "" {
		return nil, nil
	}
	list, err := header.AddressList(key)
	if err != nil {
		return nil, fmt.Errorf("malformed %s header: %w", key, err)
	}
	out := make([]Address, 0, len(list))
	for _, a := range list {
		out = append(out, Address{Name: a.Name, Address: a.Address})
	}
	return out, nil
}

func firstAddress(header mail.Header, key string) (Address, error) {
	list, err := addressList(header, key)
	if err != nil || len(list) == 0 {
		return Address{}, err
	}
	return list[0], nil
}

func messageIDList(v string) []string {
	fields := strings.Fields(v)
	if len(fields) == 0 {
		return nil
	}
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

type mimeWalker struct {
	text        strings.Builder
	html        strings.Builder
	attachments []Attachment
	total       int
	maxTotal    int
	parts       int
}

func (p *mimeWalker) walk(header textproto.MIMEHeader, body io.Reader, depth int) error {
	if depth > maxMIMEDepth {
		return errors.New("message MIME nesting too deep")
	}
	p.parts++
	if p.parts > maxMIMEParts {
		return errors.New("too many MIME parts")
	}

	ct := strings.TrimSpace(header.Get("Content-Type"))
	if ct == "" {
		ct = "text/plain"
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return fmt.Errorf("malformed Content-Type: %w", err)
	}
	mediaType = strings.ToLower(mediaType)

	disp := ""
	if d := strings.TrimSpace(header.Get("Content-Disposition")); d != "" {
		dispMedia, _, err := mime.ParseMediaType(d)
		if err != nil {
			return fmt.Errorf("malformed Content-Disposition: %w", err)
		}
		disp = strings.ToLower(dispMedia)
	}

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return errors.New("multipart message has no boundary")
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("malformed multipart body: %w", err)
			}
			if err := p.walk(part.Header, part, depth+1); err != nil {
				_ = part.Close()
				return err
			}
			_ = part.Close()
		}
	}

	if disp == "attachment" || mediaType == "message/rfc822" ||
		(mediaType != "text/plain" && mediaType != "text/html") {
		data, err := p.readPart(header, body)
		if err != nil {
			return err
		}
		contentID := strings.TrimSpace(header.Get("Content-Id"))
		contentID = strings.TrimPrefix(strings.TrimSuffix(contentID, ">"), "<")
		p.attachments = append(p.attachments, Attachment{
			ContentType:        mediaType,
			ContentDisposition: disp,
			ContentID:          contentID,
			Content:            data,
		})
		return nil
	}

	data, err := p.readPart(header, body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	if mediaType == "text/html" {
		if p.html.Len() > 0 {
			p.html.WriteString("\n")
		}
		p.html.Write(data)
		return nil
	}
	if p.text.Len() > 0 {
		p.text.WriteString("\n")
	}
	p.text.Write(data)
	return nil
}

// readPart decodes one leaf part's transfer encoding, enforcing the total
// decoded budget so a small compressed/base64 message cannot balloon in memory.
func (p *mimeWalker) readPart(header textproto.MIMEHeader, body io.Reader) ([]byte, error) {
	dec, err := decodeTransferEncoding(header, body)
	if err != nil {
		return nil, err
	}
	remaining := int64(p.maxTotal - p.total)
	if remaining < 0 {
		return nil, errors.New("decoded message body exceeds limit")
	}
	data, err := io.ReadAll(io.LimitReader(dec, remaining+1))
	if err != nil {
		return nil, fmt.Errorf("malformed message body: %w", err)
	}
	if int64(len(data)) > remaining {
		return nil, errors.New("decoded message body exceeds limit")
	}
	p.total += len(data)
	return data, nil
}

func decodeTransferEncoding(header textproto.MIMEHeader, body io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(header.Get("Content-Transfer-Encoding"))) {
	case "", "7bit", "8bit", "binary":
		return body, nil
	case "quoted-printable":
		return quotedprintable.NewReader(body), nil
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, body), nil
	default:
		return nil, errors.New("unsupported Content-Transfer-Encoding")
	}
}
