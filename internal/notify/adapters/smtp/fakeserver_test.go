package smtp

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fake server identities and replies. Every reply text that is not a bare
// code holds secretReply, so a test can check it never reaches an error.
const (
	fakeUser    = "mailer-user"
	fakePass    = "pw-SECRET-7f3a" //nolint:gosec // G101: a fake test value, not a credential
	secretReply = "SECRETREPLY"
)

// newCert returns a self-signed ECDSA certificate valid for names (DNS names
// or IP literals) and its parsed form.
func newCert(t *testing.T, names ...string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: names[0]},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf
}

// fakeConfig scripts one fake SMTP server.
type fakeConfig struct {
	implicitTLS    bool              // TLS on connect instead of STARTTLS
	noSTARTTLS     bool              // never offer STARTTLS
	auth           string            // AUTH extension parameters; "" offers none
	user, pass     string            // credentials the server accepts
	rcpt           map[string]string // RCPT reply per address; default 250
	dataCmd        string            // reply to DATA; default 354
	dataEnd        string            // reply after the final dot; default 250
	closeAfterData bool              // close instead of reading QUIT
	stall          bool              // never send the greeting
	endlessGreet   bool              // send a greeting line that never ends
	endlessEHLO    bool              // answer EHLO with "250-" lines that never end
	stallQuit      bool              // never answer QUIT
	cutHandshake   bool              // close the connection at the TLS handshake
	maxTLS         uint16            // highest TLS version offered; 0 = Go default
	cert           *tls.Certificate  // server certificate; nil = trusted, for 127.0.0.1
	untrusted      bool              // leave cert out of the client's roots
}

// fakeServer is an in-process SMTP server on 127.0.0.1 that records what it
// receives.
type fakeServer struct {
	cfg   fakeConfig
	ln    net.Listener
	roots *x509.CertPool

	mu     sync.Mutex
	events []string // command lines received, in order, and "TLS" once a handshake is done
	raw    [][]byte // each message as received, still dot-stuffed
	bodies [][]byte // each message after removing the dot-stuffing
	conns  []net.Conn

	closed chan struct{} // closed when the first session ends
	once   sync.Once
	wg     sync.WaitGroup
}

// newFakeServer starts a scripted server; it stops at the end of the test.
func newFakeServer(t *testing.T, cfg fakeConfig) *fakeServer {
	t.Helper()
	if cfg.user == "" && cfg.pass == "" {
		cfg.user, cfg.pass = fakeUser, fakePass
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &fakeServer{cfg: cfg, ln: ln, roots: x509.NewCertPool(), closed: make(chan struct{})}
	if s.cfg.cert == nil {
		c, _ := newCert(t, "127.0.0.1", "localhost")
		s.cfg.cert = &c
	}
	if !cfg.untrusted {
		s.roots.AddCert(s.cfg.cert.Leaf)
	}
	s.wg.Add(1)
	go s.serve()
	t.Cleanup(s.stop)
	return s
}

// port is the port the server listens on.
func (s *fakeServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeServer) stop() {
	_ = s.ln.Close()
	s.mu.Lock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *fakeServer) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.once.Do(func() { close(s.closed) })
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			s.session(conn)
		}()
	}
}

func (s *fakeServer) record(ev string) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}

// Events returns a copy of the recorded events.
func (s *fakeServer) Events() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

// Bodies returns the messages received, without dot-stuffing, and as sent.
func (s *fakeServer) Bodies() (bodies, raw [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.bodies...), append([][]byte(nil), s.raw...)
}

// has reports whether an event starts with prefix.
func (s *fakeServer) has(prefix string) bool {
	return s.index(prefix) >= 0
}

// index returns the position of the first event starting with prefix, or -1.
func (s *fakeServer) index(prefix string) int {
	for i, ev := range s.Events() {
		if strings.HasPrefix(ev, prefix) {
			return i
		}
	}
	return -1
}

func (s *fakeServer) tlsConfig() *tls.Config {
	c := &tls.Config{Certificates: []tls.Certificate{*s.cfg.cert}}
	if s.cfg.maxTLS != 0 {
		c.MinVersion = tls.VersionTLS10
		c.MaxVersion = s.cfg.maxTLS
	}
	return c
}

// handshake runs the server side of TLS on conn, or closes it when the
// script cuts the handshake. It returns nil when the session must end.
func (s *fakeServer) handshake(conn net.Conn) net.Conn {
	if s.cfg.cutHandshake {
		_ = conn.Close()
		return nil
	}
	tc := tls.Server(conn, s.tlsConfig())
	if err := tc.Handshake(); err != nil {
		s.record("TLS-ERROR")
		return nil
	}
	s.record("TLS")
	return tc
}

func (s *fakeServer) session(conn net.Conn) {
	if s.cfg.stall {
		// Read until the client closes the connection.
		_, _ = conn.Read(make([]byte, 1))
		return
	}
	tlsOn := false
	if s.cfg.implicitTLS {
		if conn = s.handshake(conn); conn == nil {
			return
		}
		tlsOn = true
	}
	r := bufio.NewReader(conn)
	reply := func(lines ...string) bool {
		_, err := conn.Write([]byte(strings.Join(lines, "\r\n") + "\r\n"))
		return err == nil
	}
	readLine := func() (string, bool) {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", false
		}
		line = strings.TrimRight(line, "\r\n")
		s.record(line)
		return line, true
	}
	if s.cfg.endlessGreet {
		_, _ = conn.Write([]byte("220 "))
		flood(conn, bytes.Repeat([]byte("a"), 32<<10))
		return
	}
	if !reply("220 fake.example.com ESMTP " + secretReply) {
		return
	}
	for {
		line, ok := readLine()
		if !ok {
			return
		}
		verb := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(verb, "EHLO ") && s.cfg.endlessEHLO:
			flood(conn, bytes.Repeat([]byte("250-"+secretReply+"\r\n"), 2<<10))
			return
		case strings.HasPrefix(verb, "EHLO "):
			ext := []string{"250-fake.example.com " + secretReply}
			if !tlsOn && !s.cfg.noSTARTTLS {
				ext = append(ext, "250-STARTTLS")
			}
			if s.cfg.auth != "" {
				ext = append(ext, "250-AUTH "+s.cfg.auth)
			}
			ext = append(ext, "250 HELP")
			reply(ext...)
		case strings.HasPrefix(verb, "HELO "):
			reply("250 fake.example.com")
		case verb == "STARTTLS":
			if tlsOn || s.cfg.noSTARTTLS {
				reply("503 5.5.1 " + secretReply)
				continue
			}
			reply("220 2.0.0 ready")
			if conn = s.handshake(conn); conn == nil {
				return
			}
			tlsOn = true
			r = bufio.NewReader(conn)
		case strings.HasPrefix(verb, "AUTH PLAIN "):
			got, _ := base64.StdEncoding.DecodeString(line[len("AUTH PLAIN "):])
			if string(got) == "\x00"+s.cfg.user+"\x00"+s.cfg.pass {
				reply("235 2.7.0 accepted")
			} else {
				reply("535 5.7.8 " + secretReply)
			}
		case verb == "AUTH LOGIN":
			reply("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			u, ok := readLine()
			if !ok {
				return
			}
			reply("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			p, ok := readLine()
			if !ok {
				return
			}
			gu, _ := base64.StdEncoding.DecodeString(u)
			gp, _ := base64.StdEncoding.DecodeString(p)
			if string(gu) == s.cfg.user && string(gp) == s.cfg.pass {
				reply("235 2.7.0 accepted")
			} else {
				reply("535 5.7.8 " + secretReply)
			}
		case strings.HasPrefix(verb, "AUTH "):
			reply("504 5.5.4 " + secretReply)
		case strings.HasPrefix(verb, "MAIL FROM:"):
			reply("250 2.1.0 " + secretReply)
		case strings.HasPrefix(verb, "RCPT TO:"):
			addr := strings.TrimSuffix(strings.TrimPrefix(line[len("RCPT TO:"):], "<"), ">")
			if rep, ok := s.cfg.rcpt[addr]; ok {
				reply(rep)
			} else {
				reply("250 2.1.5 " + secretReply + " " + addr)
			}
		case verb == "DATA":
			cmd := s.cfg.dataCmd
			if cmd == "" {
				cmd = "354 go ahead " + secretReply
			}
			reply(cmd)
			if !strings.HasPrefix(cmd, "354") {
				continue
			}
			if !s.readData(r) {
				return
			}
			end := s.cfg.dataEnd
			if end == "" {
				end = "250 2.0.0 queued " + secretReply
			}
			reply(end)
			if s.cfg.closeAfterData {
				return
			}
		case verb == "RSET", verb == "NOOP":
			reply("250 2.0.0 ok")
		case verb == "QUIT" && s.cfg.stallQuit:
			// Read until the client closes the connection.
			_, _ = r.ReadByte()
			return
		case verb == "QUIT":
			reply("221 2.0.0 bye")
			return
		default:
			reply("500 5.5.2 " + secretReply)
		}
	}
}

// readData reads one message up to the line ".", keeping the raw bytes and
// the bytes with the dot-stuffing removed (RFC 5321 §4.5.2).
func (s *fakeServer) readData(r *bufio.Reader) bool {
	var raw, body bytes.Buffer
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return false
		}
		if line == ".\r\n" {
			break
		}
		raw.WriteString(line)
		body.WriteString(strings.TrimPrefix(line, "."))
	}
	s.mu.Lock()
	s.raw = append(s.raw, raw.Bytes())
	s.bodies = append(s.bodies, body.Bytes())
	s.mu.Unlock()
	s.record("<message>")
	return true
}

// flood writes chunk to conn up to 8 MiB, well past the client's read cap,
// then holds the connection open until the client closes it. A client
// without a cap reads it all and then waits for its deadline.
func flood(conn net.Conn, chunk []byte) {
	for sent := 0; sent < 8<<20; sent += len(chunk) {
		if _, err := conn.Write(chunk); err != nil {
			return
		}
	}
	_, _ = conn.Read(make([]byte, 1))
}
