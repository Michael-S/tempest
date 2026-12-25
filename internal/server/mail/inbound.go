package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-smtp"

	"zenhack.net/go/tempest/internal/server/database"
)

// Inbound SMTP delivery (M17-05).
//
// The server is a thin, strict SMTP front end over M17-04's mailbox store:
// it resolves recipients to live mailboxes, parses the message, and hands the
// raw bytes plus the parsed form to the server's Deliver callback. It is not
// an open relay: every recipient domain must equal the configured inbound
// domain and every local part must name a live mailbox, and unknown, revoked
// and disabled addresses are intentionally indistinguishable.

// InboundConfig is the listener's policy. Zero limits get the R3 defaults.
type InboundConfig struct {
	Domain          string
	ListenAddr      string
	TLSConfig       *tls.Config
	MaxMessageBytes int64
	MaxRecipients   int
	MaxSessions     int
	SenderRate      time.Duration
}

// InboundHandler is the server-side half of the listener. Resolve maps a
// recipient address to a live mailbox (ok=false for unknown, revoked and
// disabled alike). Deliver stores one message for the resolved mailboxes and
// returns an error for any temporary storage failure. OnReject, when set, is
// called with a short sanitized reason for rejected transactions.
type InboundHandler struct {
	Resolve  func(ctx context.Context, address string) (database.Mailbox, bool, error)
	Deliver  func(ctx context.Context, mailboxes []database.Mailbox, raw []byte, parsed ParsedMessage) error
	OnReject func(reason string)
}

// InboundServer owns one go-smtp server and its listener.
type InboundServer struct {
	cfg     InboundConfig
	log     *slog.Logger
	handler InboundHandler
	smtp    *smtp.Server
	ln      net.Listener
	done    chan struct{}

	mu       sync.Mutex
	closed   bool
	sessions int
	// senderNext is the earliest time each envelope sender may send again.
	senderNext map[string]time.Time

	accepted atomic.Int64
	rejected atomic.Int64
}

// NewInboundServer validates cfg and prepares the listener (but does not bind
// it until ListenAndServe).
func NewInboundServer(cfg InboundConfig, log *slog.Logger, handler InboundHandler) *InboundServer {
	if cfg.MaxMessageBytes <= 0 {
		cfg.MaxMessageBytes = InboundMaxMessageBytes
	}
	if cfg.MaxRecipients <= 0 {
		cfg.MaxRecipients = InboundMaxRecipients
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = InboundMaxSessions
	}
	if cfg.SenderRate <= 0 {
		cfg.SenderRate = time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	s := &InboundServer{
		cfg:        cfg,
		log:        log,
		handler:    handler,
		done:       make(chan struct{}),
		senderNext: make(map[string]time.Time),
	}
	srv := smtp.NewServer(s)
	srv.Addr = cfg.ListenAddr
	srv.Domain = cfg.Domain
	srv.TLSConfig = cfg.TLSConfig
	srv.MaxMessageBytes = cfg.MaxMessageBytes
	// Recipient-count limits are enforced by the session so the reply is 552
	// (RFC 5321 permanent failure) rather than go-smtp's 452.
	srv.MaxRecipients = 0
	srv.ReadTimeout = 60 * time.Second
	srv.WriteTimeout = 60 * time.Second
	srv.ErrorLog = smtpLogger{log: log}
	s.smtp = srv
	return s
}

// smtpLogger adapts go-smtp's printf logger to slog without message content.
type smtpLogger struct{ log *slog.Logger }

func (l smtpLogger) Printf(format string, v ...interface{}) {
	l.log.Debug("inbound smtp", "detail", fmt.Sprintf(format, v...))
}
func (l smtpLogger) Println(v ...interface{}) {
	l.log.Debug("inbound smtp", "detail", fmt.Sprint(v...))
}

// ListenAndServe binds cfg.ListenAddr and serves in a server-owned goroutine.
// It returns the bound address (useful with port 0) once the listener is open.
func (s *InboundServer) ListenAndServe() (string, error) {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.ln = ln
	s.mu.Unlock()
	addr := ln.Addr().String()
	go func() {
		defer close(s.done)
		if err := s.smtp.Serve(ln); err != nil && !errors.Is(err, smtp.ErrServerClosed) {
			s.log.Error("inbound smtp listener stopped", "error", err)
		}
	}()
	return addr, nil
}

// Addr returns the bound listener address, or "" before ListenAndServe.
func (s *InboundServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Stats reports accepted and rejected message counters.
func (s *InboundServer) Stats() (accepted, rejected int64) {
	return s.accepted.Load(), s.rejected.Load()
}

// Close stops accepting new connections and waits for in-flight deliveries,
// forcing connections closed if ctx expires first. Safe to call repeatedly.
func (s *InboundServer) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	ln := s.ln
	s.mu.Unlock()

	err := s.smtp.Shutdown(ctx)
	if err != nil {
		_ = s.smtp.Close()
	}
	// Serve registers the listener with go-smtp only after it starts in its
	// goroutine. Close it ourselves too so a stop immediately after
	// ListenAndServe cannot race past Shutdown and leave Accept blocked.
	if ln != nil {
		_ = ln.Close()
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		if err == nil {
			return ctx.Err()
		}
	}
	return err
}

// NewSession implements smtp.Backend. It enforces the concurrent-session cap
// (R3) and gives each connection a fresh session state.
func (s *InboundServer) NewSession(*smtp.Conn) (smtp.Session, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, smtpError(421, "service shutting down")
	}
	if s.cfg.MaxSessions > 0 && s.sessions >= s.cfg.MaxSessions {
		s.mu.Unlock()
		s.reject("too many concurrent sessions")
		return nil, smtpError(451, "too many concurrent sessions, try again later")
	}
	s.sessions++
	s.mu.Unlock()
	return &inboundSession{server: s}, nil
}

// reject records a sanitized rejection reason for audit/stats.
func (s *InboundServer) reject(reason string) {
	s.rejected.Add(1)
	if s.handler.OnReject != nil {
		s.handler.OnReject(reason)
	}
}

// allowSender enforces R3's one-message-per-second-per-sender limit. The table
// is bounded so a stream of forged envelope senders cannot exhaust memory.
func (s *InboundServer) allowSender(sender string, now time.Time) bool {
	key := strings.ToLower(strings.TrimSpace(sender))
	if key == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if next, ok := s.senderNext[key]; ok && now.Before(next) {
		return false
	}
	if len(s.senderNext) > 4096 {
		for k, t := range s.senderNext {
			if now.After(t) {
				delete(s.senderNext, k)
			}
		}
		if len(s.senderNext) > 4096 {
			s.senderNext = make(map[string]time.Time)
		}
	}
	s.senderNext[key] = now.Add(s.cfg.SenderRate)
	return true
}

type inboundSession struct {
	server     *InboundServer
	sender     string
	recipients []inboundRecipient
	closed     sync.Once
}

type inboundRecipient struct {
	address string
	mailbox database.Mailbox
}

func (s *inboundSession) Logout() error {
	s.closed.Do(func() {
		s.server.mu.Lock()
		if s.server.sessions > 0 {
			s.server.sessions--
		}
		s.server.mu.Unlock()
	})
	return nil
}

func (s *inboundSession) Reset() {
	s.sender = ""
	s.recipients = nil
}

func (s *inboundSession) Mail(from string, _ *smtp.MailOptions) error {
	from = strings.TrimSpace(from)
	if from != "" {
		if at := strings.LastIndexByte(from, '@'); at > 0 && at < len(from)-1 {
			domain := from[at+1:]
			if strings.EqualFold(domain, s.server.cfg.Domain) {
				s.server.reject("sender domain is the inbound domain")
				return smtpError(550, "sender address rejected")
			}
		}
	}
	if !s.server.allowSender(from, time.Now()) {
		s.server.reject("sender rate limit")
		return smtpError(451, "sender rate limit exceeded, try again later")
	}
	s.sender = from
	return nil
}

func (s *inboundSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	to = strings.TrimSpace(to)
	if s.server.cfg.MaxRecipients > 0 && len(s.recipients) >= s.server.cfg.MaxRecipients {
		s.server.reject("too many recipients")
		return smtpError(552, "too many recipients")
	}
	at := strings.LastIndexByte(to, '@')
	if at <= 0 || at == len(to)-1 {
		s.server.reject("malformed recipient")
		return smtpError(550, "recipient address rejected")
	}
	domain := to[at+1:]
	if !strings.EqualFold(domain, s.server.cfg.Domain) {
		s.server.reject("recipient domain not served")
		return smtpError(550, "recipient address rejected")
	}
	mailbox, ok, err := s.server.handler.Resolve(context.Background(), to)
	if err != nil {
		s.server.log.Error("inbound smtp: resolving recipient", "error", err)
		s.server.reject("recipient lookup failed")
		return smtpError(451, "temporary failure, try again later")
	}
	if !ok {
		// Unknown, revoked and disabled addresses are all the same answer:
		// never reveal whether an address ever existed (R3).
		s.server.reject("unknown recipient")
		return smtpError(550, "recipient address rejected")
	}
	s.recipients = append(s.recipients, inboundRecipient{address: to, mailbox: mailbox})
	return nil
}

func (s *inboundSession) Data(r io.Reader) error {
	if len(s.recipients) == 0 {
		return smtpError(503, "no recipients")
	}
	max := s.server.cfg.MaxMessageBytes
	raw, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		if errors.Is(err, smtp.ErrDataTooLarge) {
			s.server.reject("message too large")
			return smtpError(552, "message exceeds maximum size")
		}
		s.server.reject("message read failed")
		return smtpError(451, "temporary failure reading message")
	}
	if int64(len(raw)) > max {
		s.server.reject("message too large")
		return smtpError(552, "message exceeds maximum size")
	}
	parsed, err := ParseMessage(raw, s.sender)
	if err != nil {
		// Malformed MIME/headers are a permanent protocol error (R4). The
		// underlying error is not echoed back to the SMTP client.
		s.server.log.Debug("inbound smtp: rejected malformed message", "error", err)
		s.server.reject("malformed message")
		return smtpError(554, "message rejected: malformed content")
	}

	// One copy per distinct mailbox; duplicate RCPTs must not store twice.
	seen := make(map[string]bool, len(s.recipients))
	mailboxes := make([]database.Mailbox, 0, len(s.recipients))
	for _, r := range s.recipients {
		if seen[r.mailbox.ID] {
			continue
		}
		seen[r.mailbox.ID] = true
		mailboxes = append(mailboxes, r.mailbox)
	}
	if err := s.server.handler.Deliver(context.Background(), mailboxes, raw, parsed); err != nil {
		// R5: a storage failure is temporary and must not leave residue; the
		// handler rolls back its partial work before returning the error.
		s.server.log.Error("inbound smtp: storage failed", "error", err)
		s.server.reject("storage failure")
		return smtpError(451, "temporary failure storing message")
	}
	s.server.accepted.Add(1)
	return nil
}

func smtpError(code int, message string) *smtp.SMTPError {
	return &smtp.SMTPError{Code: code, EnhancedCode: smtp.EnhancedCodeNotSet, Message: message}
}
