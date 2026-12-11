package smtp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	netsmtp "net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// Time limits of ADR 0017 decision 6, and the wait for the reply to QUIT
// once the message is accepted.
const (
	dialTimeout    = 10 * time.Second
	sessionTimeout = 60 * time.Second
	quitTimeout    = 5 * time.Second
)

// maxSessionRead caps the bytes read from the server in one session, TLS
// records included. net/smtp buffers a reply line, and a multi-line reply,
// without bound; before the certificate is checked under STARTTLS anything
// on the path could stream one until the deadline. It is an internal
// safety bound, like a read buffer.
const maxSessionRead = 1 << 20

// errReplyTooLarge fails every read once the server sent more than
// maxSessionRead bytes. classify maps it to a retryable "smtp: <step>
// failed".
var errReplyTooLarge = errors.New("smtp: reply too large")

// cappedConn fails reads with errReplyTooLarge once left bytes are used up.
// It is used by one session at a time.
type cappedConn struct {
	net.Conn
	left int64
}

func (c *cappedConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, errReplyTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.Conn.Read(p)
	c.left -= int64(n)
	return n, err
}

// The SMTP_TLS modes.
const (
	ModeSTARTTLS = "starttls"
	ModeTLS      = "tls"
)

// Options configures a Notifier. Every field but Username, Password and
// RootCAs is required; Username and Password are set together or not at
// all.
type Options struct {
	Host     string // SMTP_HOST: a host name or an IP literal without brackets
	Port     int
	TLS      string // ModeSTARTTLS or ModeTLS
	Username string
	Password config.Secret
	From     string // the envelope sender
	HeloName string // the EHLO name: the host of PUBLIC_URL
	// RootCAs verifies the server's certificate; nil means the system
	// roots. Only tests set it.
	RootCAs *x509.CertPool
}

// Notifier sends built email messages to one SMTP server over TLS (ADR 0017
// decisions 3 and 6). It is safe for concurrent use: each Send opens its
// own connection.
type Notifier struct {
	host        string
	addr        string
	implicitTLS bool
	username    string
	password    config.Secret
	from        string
	helo        string
	rootCAs     *x509.CertPool
	target      string
	quitWait    time.Duration // quitTimeout; tests shorten it
}

var _ notify.Notifier = (*Notifier)(nil)

// New checks o and returns a Notifier. Its errors are fixed text and never
// quote a value.
func New(o Options) (*Notifier, error) {
	switch {
	case !validToken(o.Host):
		return nil, errors.New("smtp: invalid host")
	case o.Port < 1 || o.Port > 65535:
		return nil, errors.New("smtp: invalid port")
	case o.TLS != ModeSTARTTLS && o.TLS != ModeTLS:
		return nil, errors.New("smtp: invalid TLS mode")
	case !validToken(o.From):
		return nil, errors.New("smtp: invalid sender")
	case !validToken(o.HeloName):
		return nil, errors.New("smtp: invalid EHLO name")
	case (o.Username == "") != (o.Password.Reveal() == ""):
		return nil, errors.New("smtp: username and password must be set together")
	}
	addr := net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
	return &Notifier{
		host:        o.Host,
		addr:        addr,
		implicitTLS: o.TLS == ModeTLS,
		username:    o.Username,
		password:    o.Password,
		from:        o.From,
		helo:        o.HeloName,
		rootCAs:     o.RootCAs,
		target:      addr + " · " + o.From,
		quitWait:    quitTimeout,
	}, nil
}

// validToken reports whether s is non-empty and holds no space or control
// character, so it cannot break an SMTP command line.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// Channel returns notify.Email.
func (n *Notifier) Channel() notify.Channel { return notify.Email }

// Target returns "host:port · from" (ADR 0017 decision 4).
func (n *Notifier) Target() string { return n.target }

// tlsConfig is the TLS client configuration: at least TLS 1.2, the
// certificate verified for the configured host, no option to skip it.
func (n *Notifier) tlsConfig() *tls.Config {
	return &tls.Config{
		ServerName: n.host,
		MinVersion: tls.VersionTLS12,
		RootCAs:    n.rootCAs,
	}
}

// Send delivers d.Body to d.Recipients in one transaction (ADR 0017
// decision 6). It returns the recipients refused with a 5xx, with or
// without an error, and a nil error only when the server accepted the
// message.
func (n *Notifier) Send(ctx context.Context, d notify.Delivery) ([]notify.Refusal, error) {
	if len(d.Recipients) == 0 {
		return nil, fail("smtp: no recipients", true)
	}
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", n.addr)
	if err != nil {
		return nil, classify(ctx, stepConnect, err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	deadline := time.Now().Add(sessionTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, classify(ctx, stepConnect, err)
	}
	return n.session(ctx, &cappedConn{Conn: conn, left: maxSessionRead}, deadline, d)
}

// session runs the SMTP dialogue on conn, which Send closes, under the
// session deadline.
func (n *Notifier) session(ctx context.Context, conn net.Conn, deadline time.Time, d notify.Delivery) ([]notify.Refusal, error) {
	if n.implicitTLS {
		tc := tls.Client(conn, n.tlsConfig())
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, classify(ctx, stepTLS, err)
		}
		conn = tc
	}
	c, err := netsmtp.NewClient(conn, n.host)
	if err != nil {
		return nil, classify(ctx, stepGreeting, err)
	}
	if err := c.Hello(n.helo); err != nil {
		return nil, classify(ctx, stepEHLO, err)
	}
	if !n.implicitTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return nil, fail("smtp: STARTTLS not offered", true)
		}
		if err := c.StartTLS(n.tlsConfig()); err != nil {
			return nil, classify(ctx, stepSTARTTLS, err)
		}
	}
	if n.username != "" {
		if err := n.auth(ctx, c); err != nil {
			return nil, err
		}
	}
	if err := c.Mail(n.from); err != nil {
		return nil, classify(ctx, stepMAIL, err)
	}

	var refused []notify.Refusal
	accepted := 0
	for _, rcpt := range d.Recipients {
		err := c.Rcpt(rcpt)
		if err == nil {
			accepted++
			continue
		}
		var te *textproto.Error
		if errors.As(err, &te) && te.Code/100 == 5 {
			refused = append(refused, notify.Refusal{Email: rcpt, Code: replyCode(te)})
			continue
		}
		// A 4xx or an I/O error ends the transaction before DATA.
		return refused, classify(ctx, stepRCPT, err)
	}
	if accepted == 0 {
		return refused, fail("smtp: all recipients refused", true)
	}

	// The body is not dot-stuffed: only the writer Data returns may carry
	// it, since it does the stuffing.
	w, err := c.Data()
	if err != nil {
		return refused, classify(ctx, stepDATA, err)
	}
	if _, err := w.Write(d.Body); err != nil {
		return refused, classify(ctx, stepDATA, err)
	}
	if err := w.Close(); err != nil {
		return refused, classify(ctx, stepDATA, err)
	}
	// The server accepted the message; a lost QUIT reply changes nothing,
	// so wait for it at most quitWait (never past the session deadline).
	if q := time.Now().Add(n.quitWait); q.Before(deadline) {
		_ = conn.SetDeadline(q)
	}
	_ = c.Quit()
	return refused, nil
}

// auth authenticates with AUTH PLAIN when the server offers it, else AUTH
// LOGIN; a server that offers neither fails permanently. It runs only after
// TLS is up, and both mechanisms refuse to start otherwise.
func (n *Notifier) auth(ctx context.Context, c *netsmtp.Client) error {
	_, params := c.Extension("AUTH")
	var plain, login bool
	for _, m := range strings.Fields(params) {
		switch strings.ToUpper(m) {
		case "PLAIN":
			plain = true
		case "LOGIN":
			login = true
		}
	}
	var a netsmtp.Auth
	switch {
	case plain:
		a = &plainAuth{username: n.username, password: n.password.Reveal()}
	case login:
		a = &loginAuth{username: n.username, password: n.password.Reveal()}
	default:
		return fail("smtp: no usable AUTH mechanism", true)
	}
	if err := c.Auth(a); err != nil {
		return classify(ctx, stepAUTH, err)
	}
	return nil
}

// The steps named in error texts.
const (
	stepConnect  = "connect"
	stepTLS      = "TLS handshake"
	stepGreeting = "greeting"
	stepEHLO     = "EHLO"
	stepSTARTTLS = "STARTTLS"
	stepAUTH     = "AUTH"
	stepMAIL     = "MAIL"
	stepRCPT     = "RCPT"
	stepDATA     = "DATA"
)

// fail returns a *notify.SendError as an error, so a caller never holds a
// typed-nil *SendError.
func fail(text string, permanent bool) error {
	return &notify.SendError{Text: text, Permanent: permanent}
}

// classify turns err from step into a *notify.SendError whose text is a
// fixed phrase plus, for a server reply, its code and enhanced status code
// (ADR 0017 decision 7). It never keeps the reply text or err's own text.
//
// Permanent: a 5xx reply to AUTH, MAIL or DATA, a certificate that fails
// verification, an AUTH the client cannot complete. Everything else, among
// them 4xx and other replies, I/O errors, other TLS handshake failures and
// time-outs, can be retried.
func classify(ctx context.Context, step string, err error) error {
	var te *textproto.Error
	if errors.As(err, &te) {
		permanent := te.Code/100 == 5 && (step == stepAUTH || step == stepMAIL || step == stepDATA)
		return fail("smtp: "+step+" refused: "+replyCode(te), permanent)
	}
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(cerr, context.DeadlineExceeded) {
			return fail("smtp: "+step+" failed: timeout", false)
		}
		return fail("smtp: "+step+" failed: cancelled", false)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fail("smtp: "+step+" failed: timeout", false)
	}
	if certError(err) {
		return fail("smtp: certificate verification failed", true)
	}
	var ae authError
	if errors.As(err, &ae) {
		return fail("smtp: AUTH aborted", true)
	}
	return fail("smtp: "+step+" failed", false)
}

// certError reports whether err is a certificate verification failure.
func certError(err error) bool {
	var verr *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &verr) || errors.As(err, &unknown) ||
		errors.As(err, &host) || errors.As(err, &invalid)
}

// replyCode returns the reply code of e, followed by its enhanced status
// code when the first space-delimited token of the reply text is one
// (d.d{1,3}.d{1,3}), such as "550 5.1.1"; otherwise the reply code alone.
func replyCode(e *textproto.Error) string {
	code := strconv.Itoa(e.Code)
	tok, _, _ := strings.Cut(e.Msg, " ")
	if enhancedCode(tok) {
		return code + " " + tok
	}
	return code
}

// enhancedCode reports whether s is exactly d.d{1,3}.d{1,3}.
func enhancedCode(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || len(parts[0]) != 1 {
		return false
	}
	for _, p := range parts {
		if len(p) < 1 || len(p) > 3 {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}
