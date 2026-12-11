package smtp

import (
	netsmtp "net/smtp"
	"strings"
)

// authError is an error of the client side of AUTH. Its text is fixed and
// never holds a credential.
type authError string

func (e authError) Error() string { return string(e) }

// The client-side AUTH failures.
const (
	errAuthNoTLS     authError = "smtp: AUTH refused without TLS"
	errAuthChallenge authError = "smtp: unexpected AUTH challenge"
)

// plainAuth is AUTH PLAIN (RFC 4616) with no authorization identity. Unlike
// net/smtp's PlainAuth it has no localhost exemption: it never starts
// without TLS (ADR 0017 decision 3).
type plainAuth struct {
	username, password string
}

func (a *plainAuth) Start(server *netsmtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errAuthNoTLS
	}
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errAuthChallenge
	}
	return nil, nil
}

// loginAuth is AUTH LOGIN: the server asks for the user name, then the
// password, each sent base64-encoded by net/smtp. It never starts without
// TLS, with no localhost exemption.
type loginAuth struct {
	username, password string
}

func (a *loginAuth) Start(server *netsmtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errAuthNoTLS
	}
	return "LOGIN", nil, nil
}

// Next answers the server's challenge: "Username:" (or "User Name") with
// the user name and "Password:" with the password, ignoring case.
func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	challenge := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.HasPrefix(challenge, "user"):
		return []byte(a.username), nil
	case strings.HasPrefix(challenge, "pass"):
		return []byte(a.password), nil
	}
	return nil, errAuthChallenge
}
