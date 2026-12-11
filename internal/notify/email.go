package notify

import (
	"bytes"
	"errors"
	"mime/quotedprintable"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Email rendering of ADR 0017 decision 15.
const (
	fromName      = "Ops Copilot"
	subjectPrefix = "[Ops Copilot] "
	// foldWidth is the line length a header is folded at where a fold
	// point exists (RFC 5322 §2.1.1).
	foldWidth = 78
	// maxHeaderLine is the hard limit of a header line without its CRLF
	// (RFC 5322 §2.1.1).
	maxHeaderLine = 998
	// maxEncodedWord is the longest RFC 2047 encoded word, and
	// maxEncodedLine the longest header line that holds one (§2).
	maxEncodedWord = 75
	maxEncodedLine = 76
	// qPrefix and qSuffix wrap the text of a Q-encoded UTF-8 word.
	qPrefix = "=?utf-8?q?"
	qSuffix = "?="
)

// Errors of BuildEmail. Their text is fixed and never quotes the input.
var (
	errNoRecipient = errors.New("notify: email has no recipient")
	errBadAddress  = errors.New("notify: email address refused")
	errBadHost     = errors.New("notify: email host refused")
	errLongHeader  = errors.New("notify: email header line over 998 bytes")
)

// EmailHeader is what BuildEmail needs beside the message: the From and To
// addresses, the send id and the notification's creation time for the
// Message-ID, the Date, and Host, the host of PUBLIC_URL from PublicHost.
type EmailHeader struct {
	From      string
	To        []string
	SendID    int64
	CreatedAt time.Time
	Date      time.Time
	Host      string
}

// BuildEmail returns the RFC 5322 bytes of m (ADR 0017 decision 15): a
// plain-text, quoted-printable message whose every line ends in CRLF, with
// the headers From, To (one address per line), Subject, Date, Message-ID,
// MIME-Version, Content-Type, Content-Transfer-Encoding and Auto-Submitted.
// Header lines are folded at 78 bytes where a fold point exists and are
// never over 998 bytes; body lines are at most 76 bytes.
//
// No header carries a CR or LF from data. The subject is "[Ops Copilot] "
// and m.Title without trailing spaces, written as Q-encoded words of at most 75 bytes when it is
// not printable ASCII, holds "=?", or holds a word too long for one line;
// the title is used as Prepare left it, already cut inside Sanitize. From
// and every To address must pass ValidAddress, and Host must be a host name
// or an IP literal (written "[ip]" in the Message-ID); otherwise, or when
// To is empty, BuildEmail returns an error and no bytes.
func BuildEmail(m Message, h EmailHeader) ([]byte, error) {
	if len(h.To) == 0 {
		return nil, errNoRecipient
	}
	if !ValidAddress(h.From) {
		return nil, errBadAddress
	}
	for _, to := range h.To {
		if !ValidAddress(to) {
			return nil, errBadAddress
		}
	}
	idHost, ok := messageIDHost(h.Host)
	if !ok {
		return nil, errBadHost
	}

	var b bytes.Buffer
	to := make([]string, len(h.To))
	for i, addr := range h.To {
		to[i] = " " + addr
		if i < len(h.To)-1 {
			to[i] += ","
		}
	}
	subject, encoded := subjectUnits(subjectPrefix + m.Title)
	fields := []struct {
		name       string
		units      []string
		onePerLine bool
	}{
		{"From", []string{" Ops", " Copilot", " <" + h.From + ">"}, false},
		{"To", to, true},
		{"Subject", subject, encoded},
		{"Date", []string{" " + h.Date.Format(time.RFC1123Z)}, false},
		{"Message-ID", []string{" <notify-" + strconv.FormatInt(h.SendID, 10) + "." +
			strconv.FormatInt(h.CreatedAt.UnixMilli(), 10) + "@" + idHost + ">"}, false},
		{"MIME-Version", []string{" 1.0"}, false},
		{"Content-Type", []string{" text/plain;", " charset=utf-8"}, false},
		{"Content-Transfer-Encoding", []string{" quoted-printable"}, false},
		{"Auto-Submitted", []string{" auto-generated"}, false},
	}
	for _, f := range fields {
		if !writeField(&b, f.name, f.units, f.onePerLine) {
			return nil, errLongHeader
		}
	}
	b.WriteString("\r\n")

	// The quoted-printable writer turns every LF into CRLF, encodes
	// trailing white space, "=" and non-ASCII bytes, and breaks lines at
	// 76 bytes with soft line breaks. It is given LF line ends only: it
	// drops the LF after a lone CR followed by another byte, which would
	// leave the last line without its CRLF. Writing to a bytes.Buffer
	// cannot fail.
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(crlfToLF.Replace(emailBody(m))))
	_ = qp.Close()
	return b.Bytes(), nil
}

// crlfToLF turns CRLF and a lone CR into LF. Prepare leaves no CR in a
// message; this keeps BuildEmail's line rules for any message.
var crlfToLF = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// emailBody is the plain text of m: the title, the Severity and Project
// lines when set, then a blank line and the summary when there is one, and
// a blank line and the link when there is one. Every line ends in LF.
func emailBody(m Message) string {
	var s strings.Builder
	s.WriteString(m.Title + "\n")
	if m.Severity != "" {
		s.WriteString("Severity: " + m.Severity + "\n")
	}
	if m.Project != "" {
		s.WriteString("Project: " + m.Project + "\n")
	}
	if m.Summary != "" {
		s.WriteString("\n" + m.Summary + "\n")
	}
	if m.Link != "" {
		s.WriteString("\n" + m.Link + "\n")
	}
	return s.String()
}

// messageIDHost returns the right side of the Message-ID for host: an IP
// literal without zone as "[ip]", a host name of PublicHost's grammar as it
// is. Anything else is refused, so no data can break the header.
func messageIDHost(host string) (string, bool) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		return "[" + host + "]", true
	}
	return host, validOriginHost(host)
}

// writeField writes the header field name with its value units, each of
// which starts with a space. A line is folded before a unit, never inside
// one: before every unit after the first when onePerLine, otherwise before
// a unit that would take the line past foldWidth. It reports false when a
// line is over maxHeaderLine; b then holds a partial header, which the
// caller drops.
func writeField(b *bytes.Buffer, name string, units []string, onePerLine bool) bool {
	b.WriteString(name + ":")
	lineLen := len(name) + 1
	for i, u := range units {
		if i > 0 && (onePerLine || lineLen+len(u) > foldWidth) {
			b.WriteString("\r\n")
			lineLen = 0
		}
		b.WriteString(u)
		lineLen += len(u)
		if lineLen > maxHeaderLine {
			return false
		}
	}
	b.WriteString("\r\n")
	return true
}

// subjectUnits returns the Subject value v, without its trailing spaces,
// as units for writeField, and whether they are encoded words, which go
// one per line. A value of printable ASCII without "=?" whose words each
// fit a line is kept as it is, split before each run of spaces; with no
// trailing space, every unit ends in a word, so a folded line is never
// only white space and never ends in a fold point. Any other value becomes
// Q-encoded words.
func subjectUnits(v string) (units []string, encoded bool) {
	v = strings.TrimRight(v, " ")
	if units, ok := asciiUnits(" " + v); ok {
		return units, false
	}
	return qWords(v), true
}

// asciiUnits splits v, which starts with a space and does not end in one,
// into units of a run of spaces then a run of other bytes. It reports false when v holds a byte
// outside printable ASCII or "=?", or when a unit could not fit on a line
// after "Subject:".
func asciiUnits(v string) ([]string, bool) {
	if strings.Contains(v, "=?") {
		return nil, false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < ' ' || v[i] > '~' {
			return nil, false
		}
	}
	var units []string
	for v != "" {
		word := len(v) - len(strings.TrimLeft(v, " "))
		end := strings.IndexByte(v[word:], ' ')
		if end < 0 {
			end = len(v)
		} else {
			end += word
		}
		units = append(units, v[:end])
		v = v[end:]
	}
	for _, u := range units {
		if len("Subject:")+len(u) > maxHeaderLine {
			return nil, false
		}
	}
	return units, true
}

// qWords encodes v as RFC 2047 Q-encoded UTF-8 words, each prefixed by a
// space for writeField, one per line. The first word fits after
// "Subject: " in maxEncodedLine bytes; every word is at most
// maxEncodedWord bytes, so a continuation line is at most maxEncodedLine;
// no word splits a character. Only ASCII letters, digits and "!*+-/" stay as they are; a
// space becomes "_" and every other byte "=XX", so "=", "?", "_", controls
// and non-ASCII bytes are always encoded.
func qWords(v string) []string {
	const wrap = len(qPrefix) + len(qSuffix)
	var (
		words []string
		text  strings.Builder
	)
	limit := maxEncodedLine - len("Subject: ") - wrap
	flush := func() {
		words = append(words, " "+qPrefix+text.String()+qSuffix)
		text.Reset()
		limit = maxEncodedWord - wrap
	}
	for len(v) > 0 {
		_, size := utf8.DecodeRuneInString(v)
		enc := qEncode(v[:size])
		if text.Len() > 0 && text.Len()+len(enc) > limit {
			flush()
		}
		text.WriteString(enc)
		v = v[size:]
	}
	if text.Len() > 0 || len(words) == 0 {
		flush()
	}
	return words
}

// qEncode returns the Q encoding of the bytes of one character.
func qEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('_')
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			strings.IndexByte("!*+-/", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('=')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}
