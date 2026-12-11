package smtp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	testFrom = "ops@example.com"
	testHelo = "ops.example.com"
	rcptA    = "alice@example.com"
	rcptB    = "bob@example.org"
)

// testBody is a built message whose body holds lines that need
// dot-stuffing: ".", ".." and ".x".
var testBody = []byte("From: Ops Copilot <ops@example.com>\r\n" +
	"Subject: [Ops Copilot] Test\r\n" +
	"\r\n" +
	"first line\r\n" +
	".\r\n" +
	"..\r\n" +
	".x\r\n" +
	"last line\r\n")

// options returns Options for srv: credentials set, STARTTLS unless the
// server uses implicit TLS.
func options(srv *fakeServer) Options {
	mode := "starttls"
	if srv.cfg.implicitTLS {
		mode = "tls"
	}
	return Options{
		Host:     "127.0.0.1",
		Port:     srv.port(),
		TLS:      mode,
		Username: fakeUser,
		Password: config.NewSecret(fakePass),
		From:     testFrom,
		HeloName: testHelo,
		RootCAs:  srv.roots,
	}
}

// newNotifier builds a Notifier from o and returns it as the port, so a
// success check on its error also catches a typed-nil *SendError.
func newNotifier(t *testing.T, o Options) notify.Notifier {
	t.Helper()
	n, err := New(o)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

func send(t *testing.T, n notify.Notifier, recipients ...string) ([]notify.Refusal, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return n.Send(ctx, notify.Delivery{SendID: 7, Recipients: recipients, Body: testBody})
}

// wantSendError checks err is a *SendError with the given permanence and
// text, and that its text holds no secret, reply text or recipient.
func wantSendError(t *testing.T, err error, permanent bool, text string) {
	t.Helper()
	var se *notify.SendError
	if !errors.As(err, &se) || se == nil {
		t.Fatalf("error = %#v, want *notify.SendError", err)
	}
	if se.Permanent != permanent {
		t.Errorf("Permanent = %v, want %v (text %q)", se.Permanent, permanent, se.Text)
	}
	if text != "" && se.Text != text {
		t.Errorf("text = %q, want %q", se.Text, text)
	}
	checkSecretFree(t, err)
}

func checkSecretFree(t *testing.T, err error) {
	t.Helper()
	for _, s := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		for _, bad := range []string{fakePass, fakeUser, secretReply, rcptA, rcptB, testFrom, "example"} {
			if strings.Contains(s, bad) {
				t.Errorf("error text %q holds %q", s, bad)
			}
		}
	}
}

func TestSendSTARTTLSDeliversExactBody(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{auth: "PLAIN LOGIN"})
	n := newNotifier(t, options(srv))

	refused, err := send(t, n, rcptA, rcptB)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(refused) != 0 {
		t.Errorf("refused = %v, want none", refused)
	}
	bodies, raw := srv.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("messages = %d, want 1", len(bodies))
	}
	if !bytes.Equal(bodies[0], testBody) {
		t.Errorf("body = %q\nwant  %q", bodies[0], testBody)
	}
	if !bytes.Contains(raw[0], []byte("\r\n..\r\n...\r\n..x\r\n")) {
		t.Errorf("raw message %q is not dot-stuffed", raw[0])
	}

	ev := srv.Events()
	want := []string{
		"EHLO " + testHelo,
		"STARTTLS",
		"TLS",
		"EHLO " + testHelo,
	}
	for i, w := range want {
		if i >= len(ev) || ev[i] != w {
			t.Fatalf("events = %q, want prefix %q", ev, want)
		}
	}
	if !strings.HasPrefix(ev[4], "AUTH PLAIN ") {
		t.Errorf("event 4 = %q, want AUTH PLAIN", ev[4])
	}
	rest := ev[5:]
	wantRest := []string{
		"MAIL FROM:<" + testFrom + ">",
		"RCPT TO:<" + rcptA + ">",
		"RCPT TO:<" + rcptB + ">",
		"DATA",
		"<message>",
	}
	for i, w := range wantRest {
		if i >= len(rest) || rest[i] != w {
			t.Fatalf("events after AUTH = %q, want prefix %q", rest, wantRest)
		}
	}
	// The credentials go on the wire only base64-encoded.
	for _, e := range ev {
		if strings.Contains(e, fakePass) || strings.Contains(e, fakeUser) {
			t.Errorf("event %q holds a raw credential", e)
		}
	}
}

func TestSendImplicitTLS(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{implicitTLS: true, auth: "PLAIN"})
	n := newNotifier(t, options(srv))

	if _, err := send(t, n, rcptA); err != nil {
		t.Fatalf("Send: %v", err)
	}
	ev := srv.Events()
	if len(ev) < 2 || ev[0] != "TLS" || ev[1] != "EHLO "+testHelo {
		t.Errorf("events = %q, want TLS then EHLO", ev)
	}
	if srv.has("STARTTLS") {
		t.Error("STARTTLS sent in tls mode")
	}
	if bodies, _ := srv.Bodies(); len(bodies) != 1 || !bytes.Equal(bodies[0], testBody) {
		t.Errorf("bodies = %q, want the test body", bodies)
	}
}

func TestSendWithoutCredentialsSkipsAuth(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{})
	o := options(srv)
	o.Username, o.Password = "", config.Secret{}
	n := newNotifier(t, o)

	if _, err := send(t, n, rcptA); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if srv.has("AUTH") {
		t.Errorf("AUTH sent without credentials: %q", srv.Events())
	}
}

func TestSendNoSTARTTLS(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{noSTARTTLS: true, auth: "PLAIN LOGIN"})
	n := newNotifier(t, options(srv))

	refused, err := send(t, n, rcptA)
	wantSendError(t, err, true, "smtp: STARTTLS not offered")
	if refused != nil {
		t.Errorf("refused = %v, want nil", refused)
	}
	if srv.has("AUTH") || srv.has("MAIL") {
		t.Errorf("AUTH or MAIL sent without TLS: %q", srv.Events())
	}
}

func TestSendTLSFailuresSendNothing(t *testing.T) {
	other, _ := newCert(t, "mail.example.org")
	stranger, _ := newCert(t, "127.0.0.1", "localhost")
	tests := []struct {
		name      string
		cfg       fakeConfig
		permanent bool
		text      string
	}{
		{"unknown authority", fakeConfig{cert: &stranger, untrusted: true}, true,
			"smtp: certificate verification failed"},
		{"unknown authority tls", fakeConfig{implicitTLS: true, cert: &stranger, untrusted: true}, true,
			"smtp: certificate verification failed"},
		{"other name", fakeConfig{cert: &other}, true, "smtp: certificate verification failed"},
		{"tls 1.1", fakeConfig{maxTLS: tls.VersionTLS11}, false, "smtp: STARTTLS failed"},
		{"tls 1.1 implicit", fakeConfig{implicitTLS: true, maxTLS: tls.VersionTLS11}, false, "smtp: TLS handshake failed"},
		{"handshake cut", fakeConfig{cutHandshake: true}, false, "smtp: STARTTLS failed"},
		{"handshake cut implicit", fakeConfig{implicitTLS: true, cutHandshake: true}, false, "smtp: TLS handshake failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.auth = "PLAIN LOGIN"
			srv := newFakeServer(t, tt.cfg)
			n := newNotifier(t, options(srv))

			_, err := send(t, n, rcptA)
			wantSendError(t, err, tt.permanent, tt.text)
			if srv.has("AUTH") || srv.has("MAIL") {
				t.Errorf("AUTH or MAIL sent after a failed handshake: %q", srv.Events())
			}
		})
	}
}

func TestTLSConfigPinsVersionAndName(t *testing.T) {
	n, err := New(Options{Host: "smtp.example.com", Port: 587, TLS: "starttls", From: testFrom, HeloName: testHelo})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c := n.tlsConfig()
	if c.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %#x, want TLS 1.2", c.MinVersion)
	}
	if c.ServerName != "smtp.example.com" {
		t.Errorf("ServerName = %q", c.ServerName)
	}
	if c.InsecureSkipVerify {
		t.Error("InsecureSkipVerify set")
	}
}

func TestSendAuthMechanisms(t *testing.T) {
	tests := []struct {
		name  string
		auth  string
		want  string // AUTH line prefix the server must see
		error string // "" for success
	}{
		{"plain preferred", "LOGIN PLAIN", "AUTH PLAIN ", ""},
		{"login only", "LOGIN", "AUTH LOGIN", ""},
		{"xoauth2 only", "XOAUTH2", "", "smtp: no usable AUTH mechanism"},
		{"none", "", "", "smtp: no usable AUTH mechanism"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newFakeServer(t, fakeConfig{auth: tt.auth})
			n := newNotifier(t, options(srv))

			_, err := send(t, n, rcptA)
			if tt.error != "" {
				wantSendError(t, err, true, tt.error)
				if srv.has("AUTH") || srv.has("MAIL") {
					t.Errorf("AUTH or MAIL sent: %q", srv.Events())
				}
				return
			}
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			i := srv.index(tt.want)
			if i < 0 {
				t.Fatalf("no %q in %q", tt.want, srv.Events())
			}
			if ti := srv.index("TLS"); ti < 0 || ti > i {
				t.Errorf("AUTH at %d before TLS at %d", i, ti)
			}
		})
	}
}

func TestSendAuthRefused(t *testing.T) {
	tests := []struct {
		mech      string
		permanent bool
	}{{"PLAIN", true}, {"LOGIN", true}}
	for _, tt := range tests {
		t.Run(tt.mech, func(t *testing.T) {
			srv := newFakeServer(t, fakeConfig{auth: tt.mech, user: fakeUser, pass: "other"})
			n := newNotifier(t, options(srv))

			_, err := send(t, n, rcptA)
			wantSendError(t, err, tt.permanent, "smtp: AUTH refused: 535 5.7.8")
			if srv.has("MAIL") {
				t.Error("MAIL sent after a refused AUTH")
			}
		})
	}
}

func TestSendRecipientReplies(t *testing.T) {
	tests := []struct {
		name      string
		rcpt      map[string]string
		refused   []notify.Refusal
		delivered bool
		permanent bool
		text      string // "" for a nil error
	}{
		{
			name:      "one refused",
			rcpt:      map[string]string{rcptB: "550 5.1.1 " + secretReply + " " + rcptB},
			refused:   []notify.Refusal{{Email: rcptB, Code: "550 5.1.1"}},
			delivered: true,
		},
		{
			name: "all refused",
			rcpt: map[string]string{
				rcptA: "550 5.1.1 " + secretReply,
				rcptB: "553 5.1.3 " + secretReply,
			},
			refused:   []notify.Refusal{{Email: rcptA, Code: "550 5.1.1"}, {Email: rcptB, Code: "553 5.1.3"}},
			permanent: true,
			text:      "smtp: all recipients refused",
		},
		{
			name: "refused then busy",
			rcpt: map[string]string{
				rcptA: "550 5.1.1 " + secretReply,
				rcptB: "451 4.3.0 " + secretReply,
			},
			refused: []notify.Refusal{{Email: rcptA, Code: "550 5.1.1"}},
			text:    "smtp: RCPT refused: 451 4.3.0",
		},
		{
			name:    "busy first",
			rcpt:    map[string]string{rcptA: "450 4.2.1 " + secretReply},
			refused: nil,
			text:    "smtp: RCPT refused: 450 4.2.1",
		},
		{
			name:      "no enhanced code",
			rcpt:      map[string]string{rcptB: "550 no such user " + secretReply},
			refused:   []notify.Refusal{{Email: rcptB, Code: "550"}},
			delivered: true,
		},
		{
			name:      "long enhanced code",
			rcpt:      map[string]string{rcptB: "550 5.1.1234 " + secretReply},
			refused:   []notify.Refusal{{Email: rcptB, Code: "550"}},
			delivered: true,
		},
		{
			name:      "glued enhanced code",
			rcpt:      map[string]string{rcptB: "550 5.1.1<" + rcptB + ">"},
			refused:   []notify.Refusal{{Email: rcptB, Code: "550"}},
			delivered: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newFakeServer(t, fakeConfig{auth: "PLAIN", rcpt: tt.rcpt})
			n := newNotifier(t, options(srv))

			refused, err := send(t, n, rcptA, rcptB)
			if tt.text == "" {
				if err != nil {
					t.Fatalf("Send: %v", err)
				}
			} else {
				wantSendError(t, err, tt.permanent, tt.text)
			}
			if fmt.Sprint(refused) != fmt.Sprint(tt.refused) {
				t.Errorf("refused = %v, want %v", refused, tt.refused)
			}
			if got := srv.has("DATA"); got != tt.delivered {
				t.Errorf("DATA sent = %v, want %v (events %q)", got, tt.delivered, srv.Events())
			}
		})
	}
}

func TestSendDataReplies(t *testing.T) {
	tests := []struct {
		name      string
		cfg       fakeConfig
		permanent bool
		text      string
	}{
		{"end busy", fakeConfig{dataEnd: "451 4.3.0 " + secretReply}, false, "smtp: DATA refused: 451 4.3.0"},
		{"end refused", fakeConfig{dataEnd: "554 5.6.0 " + secretReply}, true, "smtp: DATA refused: 554 5.6.0"},
		{"command busy", fakeConfig{dataCmd: "451 4.3.0 " + secretReply}, false, "smtp: DATA refused: 451 4.3.0"},
		{"command refused", fakeConfig{dataCmd: "554 " + secretReply}, true, "smtp: DATA refused: 554"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.auth = "PLAIN"
			srv := newFakeServer(t, tt.cfg)
			n := newNotifier(t, options(srv))

			_, err := send(t, n, rcptA)
			wantSendError(t, err, tt.permanent, tt.text)
		})
	}
}

func TestSendAcceptedThenClosedBeforeQuit(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{auth: "PLAIN", closeAfterData: true})
	n := newNotifier(t, options(srv))

	if _, err := send(t, n, rcptA); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if bodies, _ := srv.Bodies(); len(bodies) != 1 {
		t.Errorf("messages = %d, want 1", len(bodies))
	}
}

func TestSendStallTimesOut(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{stall: true})
	n := newNotifier(t, options(srv))

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := n.Send(ctx, notify.Delivery{Recipients: []string{rcptA}, Body: testBody})
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Send took %v, want about 300ms", d)
	}
	wantSendError(t, err, false, "")
	if !strings.HasSuffix(err.Error(), ": timeout") {
		t.Errorf("text = %q, want a time-out", err.Error())
	}
}

func TestSendCancelClosesConnection(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{stall: true})
	n := newNotifier(t, options(srv))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	done := make(chan error, 1)
	go func() {
		_, err := n.Send(ctx, notify.Delivery{Recipients: []string{rcptA}, Body: testBody})
		done <- err
	}()
	select {
	case <-srv.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the server never saw the connection close")
	}
	select {
	case err := <-done:
		wantSendError(t, err, false, "")
		if !strings.HasSuffix(err.Error(), ": cancelled") {
			t.Errorf("text = %q, want cancelled", err.Error())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Send did not return after cancel")
	}
}

func TestSendNoRecipients(t *testing.T) {
	n := newNotifier(t, Options{Host: "127.0.0.1", Port: 1, TLS: "tls", From: testFrom, HeloName: testHelo})
	_, err := send(t, n)
	wantSendError(t, err, true, "smtp: no recipients")
}

func TestSendConnectFails(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{})
	o := options(srv)
	srv.stop()
	n := newNotifier(t, o)

	_, err := send(t, n, rcptA)
	wantSendError(t, err, false, "smtp: connect failed")
}

func TestAuthStartRefusesWithoutTLS(t *testing.T) {
	auths := map[string]smtp.Auth{
		"PLAIN": &plainAuth{username: fakeUser, password: fakePass},
		"LOGIN": &loginAuth{username: fakeUser, password: fakePass},
	}
	for name, a := range auths {
		t.Run(name, func(t *testing.T) {
			for _, host := range []string{"localhost", "127.0.0.1", "::1", "smtp.example.com"} {
				mech, resp, err := a.Start(&smtp.ServerInfo{Name: host, TLS: false, Auth: []string{name}})
				if err == nil {
					t.Errorf("Start(%s, no TLS) = %q, %q, nil; want an error", host, mech, resp)
				}
				if err != nil && strings.Contains(err.Error(), fakePass) {
					t.Errorf("error %q holds the password", err)
				}
			}
			mech, _, err := a.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true})
			if err != nil || mech != name {
				t.Errorf("Start(TLS) = %q, %v; want %q, nil", mech, err, name)
			}
		})
	}
}

func TestPlainAuthResponse(t *testing.T) {
	a := &plainAuth{username: fakeUser, password: fakePass}
	_, resp, err := a.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if want := "\x00" + fakeUser + "\x00" + fakePass; string(resp) != want {
		t.Errorf("resp = %q, want %q", resp, want)
	}
	if _, err := a.Next([]byte("more?"), true); err == nil {
		t.Error("Next(more) = nil error, want an error")
	}
}

func TestLoginAuthChallenges(t *testing.T) {
	a := &loginAuth{username: fakeUser, password: fakePass}
	if _, resp, err := a.Start(&smtp.ServerInfo{Name: "smtp.example.com", TLS: true}); err != nil || resp != nil {
		t.Fatalf("Start = %q, %v; want nil, nil", resp, err)
	}
	for _, tt := range []struct{ challenge, want string }{
		{"Username:", fakeUser},
		{"username:", fakeUser},
		{"User Name", fakeUser},
		{"Password:", fakePass},
	} {
		got, err := a.Next([]byte(tt.challenge), true)
		if err != nil || string(got) != tt.want {
			t.Errorf("Next(%q) = %q, %v; want %q", tt.challenge, got, err, tt.want)
		}
	}
	if _, err := a.Next([]byte("Token:"), true); err == nil {
		t.Error("Next(unknown challenge) = nil error, want an error")
	}
	if got, err := a.Next(nil, false); got != nil || err != nil {
		t.Errorf("Next(done) = %q, %v; want nil, nil", got, err)
	}
}

func TestTarget(t *testing.T) {
	tests := []struct {
		host string
		port int
		want string
	}{
		{"smtp.example.com", 587, "smtp.example.com:587 · ops@example.com"},
		{"10.0.0.1", 465, "10.0.0.1:465 · ops@example.com"},
		{"::1", 2525, "[::1]:2525 · ops@example.com"},
	}
	for _, tt := range tests {
		n := newNotifier(t, Options{
			Host: tt.host, Port: tt.port, TLS: "starttls", Username: fakeUser,
			Password: config.NewSecret(fakePass), From: testFrom, HeloName: testHelo,
		})
		if got := n.Target(); got != tt.want {
			t.Errorf("Target() = %q, want %q", got, tt.want)
		}
		if n.Channel() != notify.Email {
			t.Errorf("Channel() = %q, want email", n.Channel())
		}
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	good := Options{
		Host: "smtp.example.com", Port: 587, TLS: "starttls", Username: fakeUser,
		Password: config.NewSecret(fakePass), From: testFrom, HeloName: testHelo,
	}
	tests := map[string]func(*Options){
		"no host":          func(o *Options) { o.Host = "" },
		"host with space":  func(o *Options) { o.Host = "smtp example.com" },
		"port 0":           func(o *Options) { o.Port = 0 },
		"port too big":     func(o *Options) { o.Port = 65536 },
		"bad mode":         func(o *Options) { o.TLS = "none" },
		"no from":          func(o *Options) { o.From = "" },
		"from with CRLF":   func(o *Options) { o.From = "ops@example.com\r\nRCPT TO:<x@example.com>" },
		"no helo":          func(o *Options) { o.HeloName = "" },
		"helo with LF":     func(o *Options) { o.HeloName = "ops.example.com\nQUIT" },
		"user no password": func(o *Options) { o.Password = config.Secret{} },
		"password no user": func(o *Options) { o.Username = "" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			o := good
			mutate(&o)
			n, err := New(o)
			if err == nil {
				t.Fatalf("New = %v, nil; want an error", n)
			}
			if strings.Contains(err.Error(), fakePass) || strings.Contains(err.Error(), "example") {
				t.Errorf("error %q quotes a value", err)
			}
		})
	}
	if _, err := New(good); err != nil {
		t.Errorf("New(good) = %v", err)
	}
}

func TestSendEndlessRepliesFailQuickly(t *testing.T) {
	tests := []struct {
		name string
		cfg  fakeConfig
		text string
	}{
		{"endless greeting", fakeConfig{endlessGreet: true}, "smtp: greeting failed"},
		{"endless EHLO", fakeConfig{endlessEHLO: true}, "smtp: EHLO failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newFakeServer(t, tt.cfg)
			n := newNotifier(t, options(srv))

			// Without the cap the client would wait for this deadline and
			// fail with a time-out text instead.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			_, err := n.Send(ctx, notify.Delivery{Recipients: []string{rcptA}, Body: testBody})
			if d := time.Since(start); d > 4*time.Second {
				t.Errorf("Send took %v, want a quick failure", d)
			}
			wantSendError(t, err, false, tt.text)
		})
	}
}

func TestCappedConnFailsPastLimit(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	go func() {
		defer func() { _ = server.Close() }()
		_, _ = server.Write(bytes.Repeat([]byte("x"), 10))
	}()
	c := &cappedConn{Conn: client, left: 6}
	got, err := io.ReadAll(c)
	if !errors.Is(err, errReplyTooLarge) {
		t.Fatalf("ReadAll error = %v, want errReplyTooLarge", err)
	}
	if len(got) > 6 {
		t.Errorf("read %d bytes, want at most 6", len(got))
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, errReplyTooLarge) {
		t.Errorf("Read after the cap = %v, want errReplyTooLarge", err)
	}
}

func TestSendQuitWaitIsShort(t *testing.T) {
	srv := newFakeServer(t, fakeConfig{auth: "PLAIN", stallQuit: true})
	n, err := New(options(srv))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.quitWait != 5*time.Second {
		t.Errorf("quitWait = %v, want 5s", n.quitWait)
	}
	n.quitWait = 200 * time.Millisecond
	var p notify.Notifier = n

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := p.Send(ctx, notify.Delivery{Recipients: []string{rcptA}, Body: testBody}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Send took %v waiting for QUIT, want about 200ms", d)
	}
	if bodies, _ := srv.Bodies(); len(bodies) != 1 {
		t.Errorf("messages = %d, want 1", len(bodies))
	}
}
