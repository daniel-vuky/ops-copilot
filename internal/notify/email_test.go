package notify_test

import (
	"bytes"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

const (
	testFrom      = "ops-copilot@example.com"
	testCreatedMs = 1765000000000
)

func testHeader(to ...string) notify.EmailHeader {
	if len(to) == 0 {
		to = []string{"alice@example.com", "bob@example.org"}
	}
	return notify.EmailHeader{
		From:      testFrom,
		To:        to,
		SendID:    7,
		CreatedAt: time.UnixMilli(testCreatedMs),
		Date:      time.Date(2026, 12, 10, 9, 30, 15, 0, time.UTC),
		Host:      "ops.example.com",
	}
}

func testMessage() notify.Message {
	return notify.Message{
		Title:    "New CVE in openssl",
		Severity: "high",
		Project:  "Payments",
		Summary:  "Two packages are affected.\nUpgrade soon.",
		Link:     "https://ops.example.com/cves/3",
	}
}

// buildEmail builds the email, checks its line rules and parses it.
func buildEmail(t *testing.T, m notify.Message, h notify.EmailHeader) (raw []byte, msg *mail.Message) {
	t.Helper()
	raw, err := notify.BuildEmail(m, h)
	if err != nil {
		t.Fatalf("BuildEmail: %v", err)
	}
	checkEmailLines(t, raw)
	msg, err = mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("mail.ReadMessage: %v\n%s", err, raw)
	}
	return raw, msg
}

// headerLines returns the physical header lines of raw, without CRLF.
func headerLines(t *testing.T, raw []byte) []string {
	t.Helper()
	head, _, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		t.Fatalf("no blank line after the header in %q", raw)
	}
	return strings.Split(string(head), "\r\n")
}

// checkEmailLines checks that every line ends in CRLF, that no header line
// is over 998 bytes, that a header line over 78 bytes has no fold point
// after the field name, and that no body line is over 76 bytes.
func checkEmailLines(t *testing.T, raw []byte) {
	t.Helper()
	if !bytes.HasSuffix(raw, []byte("\r\n")) {
		t.Errorf("message does not end in CRLF")
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\r\n"), "\r\n") {
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("line %d holds a bare CR or LF: %q", i, line)
		}
	}
	for _, line := range headerLines(t, raw) {
		if len(line) > 998 {
			t.Errorf("header line of %d bytes, over 998", len(line))
		}
		if len(line) <= 78 {
			continue
		}
		rest := strings.TrimLeft(line, " \t")
		if rest == line { // the first line of a field: skip "Name: "
			_, rest, _ = strings.Cut(line, ": ")
		}
		if strings.ContainsAny(rest, " \t") {
			t.Errorf("header line of %d bytes has a fold point: %q", len(line), line)
		}
	}
	_, body, _ := bytes.Cut(raw, []byte("\r\n\r\n"))
	for _, line := range strings.Split(string(body), "\r\n") {
		if len(line) > 76 {
			t.Errorf("body line of %d bytes, over 76: %q", len(line), line)
		}
	}
}

func decodeSubject(t *testing.T, msg *mail.Message) string {
	t.Helper()
	if n := len(msg.Header["Subject"]); n != 1 {
		t.Fatalf("%d Subject headers, want 1", n)
	}
	got, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		t.Fatalf("decode Subject %q: %v", msg.Header.Get("Subject"), err)
	}
	return got
}

func decodeBody(t *testing.T, msg *mail.Message) string {
	t.Helper()
	b, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatalf("decode body: %v", err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func TestBuildEmailHeaders(t *testing.T) {
	t.Parallel()
	_, msg := buildEmail(t, testMessage(), testHeader())

	keys := make([]string, 0, len(msg.Header))
	for k, v := range msg.Header {
		keys = append(keys, k)
		if len(v) != 1 {
			t.Errorf("%d %s headers, want 1", len(v), k)
		}
	}
	slices.Sort(keys)
	wantKeys := []string{
		"Auto-Submitted", "Content-Transfer-Encoding", "Content-Type", "Date", "From",
		"Message-Id", "Mime-Version", "Subject", "To",
	}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("headers = %v, want %v", keys, wantKeys)
	}

	from, err := mail.ParseAddress(msg.Header.Get("From"))
	if err != nil {
		t.Fatalf("parse From: %v", err)
	}
	if from.Name != "Ops Copilot" || from.Address != testFrom {
		t.Errorf("From = %q <%s>, want \"Ops Copilot\" <%s>", from.Name, from.Address, testFrom)
	}
	to, err := msg.Header.AddressList("To")
	if err != nil {
		t.Fatalf("parse To: %v", err)
	}
	var gotTo []string
	for _, a := range to {
		gotTo = append(gotTo, a.Address)
	}
	if want := testHeader().To; !slices.Equal(gotTo, want) {
		t.Errorf("To = %v, want %v", gotTo, want)
	}
	if got, want := decodeSubject(t, msg), "[Ops Copilot] New CVE in openssl"; got != want {
		t.Errorf("Subject = %q, want %q", got, want)
	}
	date, err := msg.Header.Date()
	if err != nil {
		t.Fatalf("parse Date: %v", err)
	}
	if want := testHeader().Date; !date.Equal(want) {
		t.Errorf("Date = %v, want %v", date, want)
	}
	exact := map[string]string{
		"Message-Id":                "<notify-7.1765000000000@ops.example.com>",
		"Mime-Version":              "1.0",
		"Content-Type":              "text/plain; charset=utf-8",
		"Content-Transfer-Encoding": "quoted-printable",
		"Auto-Submitted":            "auto-generated",
	}
	for k, want := range exact {
		if got := msg.Header.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestBuildEmailMessageIDForIPHost(t *testing.T) {
	t.Parallel()
	tests := []struct{ host, want string }{
		{"10.0.0.1", "<notify-7.1765000000000@[10.0.0.1]>"},
		{"::1", "<notify-7.1765000000000@[::1]>"},
		{"2001:db8::5", "<notify-7.1765000000000@[2001:db8::5]>"},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			t.Parallel()
			h := testHeader()
			h.Host = tt.host
			_, msg := buildEmail(t, testMessage(), h)
			if got := msg.Header.Get("Message-Id"); got != tt.want {
				t.Errorf("Message-ID = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildEmailBody(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		m    notify.Message
		want string
	}{
		{"every field", testMessage(),
			"New CVE in openssl\nSeverity: high\nProject: Payments\n\n" +
				"Two packages are affected.\nUpgrade soon.\n\nhttps://ops.example.com/cves/3\n"},
		{"no severity, project or link", notify.Message{Title: "Test notification", Summary: "Hello."},
			"Test notification\n\nHello.\n"},
		{"severity only", notify.Message{Title: "t", Severity: "low", Summary: "s", Link: "https://ops.example.com/"},
			"t\nSeverity: low\n\ns\n\nhttps://ops.example.com/\n"},
		{"project only", notify.Message{Title: "t", Project: "Ünïcode project", Summary: "s"},
			"t\nProject: Ünïcode project\n\ns\n"},
		{"empty summary with link", notify.Message{Title: "t", Link: "https://ops.example.com/settings"},
			"t\n\nhttps://ops.example.com/settings\n"},
		{"empty summary without link", notify.Message{Title: "t", Severity: "low"},
			"t\nSeverity: low\n"},
		{"long line and trailing space", notify.Message{Title: "t ", Summary: strings.Repeat("word ", 60) + "= done"},
			"t \n\n" + strings.Repeat("word ", 60) + "= done\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, msg := buildEmail(t, tt.m, testHeader())
			if got := decodeBody(t, msg); got != tt.want {
				t.Errorf("body = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildEmailFoldsToOnePerLine(t *testing.T) {
	t.Parallel()
	var to []string
	for i := range 50 {
		// 60 bytes: 48 of local part, "@", "example.com".
		local := strings.Repeat("r", 46) + string(rune('a'+i/26)) + string(rune('a'+i%26))
		addr := local + "@example.com"
		if len(addr) != 60 {
			t.Fatalf("address of %d bytes", len(addr))
		}
		to = append(to, addr)
	}
	raw, msg := buildEmail(t, testMessage(), testHeader(to...))

	var toLines []string
	inTo := false
	for _, line := range headerLines(t, raw) {
		switch {
		case strings.HasPrefix(line, "To:"):
			inTo = true
		case inTo && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
		default:
			inTo = false
		}
		if inTo {
			toLines = append(toLines, line)
		}
	}
	if len(toLines) != 50 {
		t.Fatalf("To spans %d lines, want 50: %q", len(toLines), toLines)
	}
	for i, line := range toLines {
		if strings.Count(line, "@") != 1 || !strings.Contains(line, to[i]) {
			t.Errorf("To line %d = %q, want only %s", i, line, to[i])
		}
	}
	got, err := msg.Header.AddressList("To")
	if err != nil {
		t.Fatalf("parse To: %v", err)
	}
	if len(got) != 50 {
		t.Errorf("To parses to %d addresses, want 50", len(got))
	}
}

func TestBuildEmailLongRecipientStaysOnOneLine(t *testing.T) {
	t.Parallel()
	local := strings.Repeat("l", 64)
	domain := strings.Repeat("d", 63) + "." + strings.Repeat("e", 63) + "." + strings.Repeat("f", 57) + ".com"
	addr := local + "@" + domain
	if len(addr) != 254 || !notify.ValidAddress(addr) {
		t.Fatalf("test address of %d bytes is not valid", len(addr))
	}
	raw, msg := buildEmail(t, testMessage(), testHeader(addr))
	found := false
	for _, line := range headerLines(t, raw) {
		if strings.Contains(line, addr) {
			found = true
			if line != "To: "+addr {
				t.Errorf("To line = %q, want To: and the address alone", line)
			}
		}
	}
	if !found {
		t.Fatalf("no header line holds the whole address: the address was folded")
	}
	if got, err := msg.Header.AddressList("To"); err != nil || len(got) != 1 || got[0].Address != addr {
		t.Errorf("To = %v, %v; want the one address", got, err)
	}
}

// subjectLines returns the physical lines of the raw Subject field.
func subjectLines(t *testing.T, raw []byte) []string {
	t.Helper()
	var lines []string
	for _, line := range headerLines(t, raw) {
		switch {
		case strings.HasPrefix(line, "Subject:"):
		case len(lines) > 0 && strings.HasPrefix(line, " "):
		case len(lines) > 0:
			return lines
		default:
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// subjectWords returns the encoded words of the raw Subject field.
func subjectWords(t *testing.T, raw []byte) []string {
	t.Helper()
	var field []string
	in := false
	for _, line := range headerLines(t, raw) {
		switch {
		case strings.HasPrefix(line, "Subject:"):
			in = true
			line = strings.TrimPrefix(line, "Subject:")
		case in && strings.HasPrefix(line, " "):
		default:
			in = false
		}
		if in {
			field = append(field, strings.Fields(line)...)
		}
	}
	return field
}

func TestBuildEmailEncodesNonASCIISubject(t *testing.T) {
	t.Parallel()
	titles := []string{
		strings.Repeat("é", 100),                     // 200 bytes of 2-byte runes
		strings.Repeat("漢", 66) + "xx",               // 3-byte runes
		strings.Repeat("😀", 50),                      // 4-byte runes
		"Mixed ascii and ünïcode with spaces_and ?=", // every special byte
	}
	for i, title := range titles {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			m := testMessage()
			m.Title = title
			raw, msg := buildEmail(t, m, testHeader())
			words := subjectWords(t, raw)
			if len(words) == 0 {
				t.Fatalf("no Subject words")
			}
			for _, line := range subjectLines(t, raw) {
				if len(line) > 76 {
					t.Errorf("Subject line of %d bytes holds an encoded word, over 76 (RFC 2047 §2): %q", len(line), line)
				}
			}
			for _, w := range words {
				if len(w) > 75 {
					t.Errorf("encoded word of %d bytes, over 75: %q", len(w), w)
				}
				if !strings.HasPrefix(w, "=?utf-8?q?") || !strings.HasSuffix(w, "?=") {
					t.Errorf("Subject word %q is not a Q-encoded word", w)
				}
			}
			if got, want := decodeSubject(t, msg), "[Ops Copilot] "+title; got != want {
				t.Errorf("Subject = %q, want %q", got, want)
			}
		})
	}
}

func TestBuildEmailEncodesEncodedWordLookAlike(t *testing.T) {
	t.Parallel()
	const title = "=?utf-8?q?https=3A=2F=2Fevil=2Eexample?="
	m, err := notify.Prepare(notify.Notification{Kind: notify.KindCVE, Title: title}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if m.Title != title {
		t.Fatalf("Prepare changed the title to %q", m.Title)
	}
	raw, msg := buildEmail(t, m, testHeader())
	if strings.Contains(string(raw), title) {
		t.Errorf("the raw message holds the title unencoded")
	}
	for _, w := range subjectWords(t, raw) {
		if len(w) > 75 || !strings.HasPrefix(w, "=?utf-8?q?") {
			t.Errorf("Subject word %q is not a Q-encoded word of at most 75 bytes", w)
		}
	}
	if got, want := decodeSubject(t, msg), "[Ops Copilot] "+title; got != want {
		t.Errorf("Subject = %q, want %q", got, want)
	}
}

func TestBuildEmailFoldsASCIISubject(t *testing.T) {
	t.Parallel()
	m := testMessage()
	m.Title = strings.Repeat("abcdefghi ", 20) + strings.Repeat("z", 120)
	raw, msg := buildEmail(t, m, testHeader())
	if got, want := decodeSubject(t, msg), "[Ops Copilot] "+m.Title; got != want {
		t.Errorf("Subject = %q, want %q", got, want)
	}
	if strings.Contains(string(raw), "=?") {
		t.Errorf("an ASCII subject was encoded")
	}
	lines := 0
	for _, line := range headerLines(t, raw) {
		if strings.HasPrefix(line, "Subject:") || (lines > 0 && strings.HasPrefix(line, " ")) {
			lines++
		} else if lines > 0 {
			break
		}
	}
	if lines < 3 {
		t.Errorf("Subject spans %d lines, want it folded", lines)
	}
}

func TestBuildEmailNoHeaderInjection(t *testing.T) {
	t.Parallel()
	const title = "x\r\nBcc: evil@example.org"
	prepared, err := notify.Prepare(notify.Notification{Kind: notify.KindCVE, Title: title}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	// The builder holds on its own too, for a title that skipped Prepare.
	for _, m := range []notify.Message{prepared, {Title: title, Summary: "s\r\nBcc: evil@example.org"}} {
		_, msg := buildEmail(t, m, testHeader())
		if _, ok := msg.Header["Bcc"]; ok {
			t.Errorf("title %q added a Bcc header", m.Title)
		}
		if subject := decodeSubject(t, msg); !strings.HasPrefix(subject, "[Ops Copilot] x") {
			t.Errorf("Subject = %q", subject)
		}
	}
	_, msg := buildEmail(t, prepared, testHeader())
	if got, want := decodeSubject(t, msg), "[Ops Copilot] x  Bcc: "+removed; got != want {
		t.Errorf("Subject = %q, want %q", got, want)
	}
}

func TestBuildEmailRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(*notify.EmailHeader)
	}{
		{"no recipient", func(h *notify.EmailHeader) { h.To = nil }},
		{"empty recipient list", func(h *notify.EmailHeader) { h.To = []string{} }},
		{"recipient with CRLF", func(h *notify.EmailHeader) {
			h.To = []string{"alice@example.com", "bob@example.org\r\nBcc: evil@example.org"}
		}},
		{"recipient with LF", func(h *notify.EmailHeader) { h.To = []string{"a@example.com\n"} }},
		{"recipient with display name", func(h *notify.EmailHeader) { h.To = []string{"Bob <bob@example.org>"} }},
		{"recipient with comma", func(h *notify.EmailHeader) { h.To = []string{"a@example.com,b@example.com"} }},
		{"upper-case recipient", func(h *notify.EmailHeader) { h.To = []string{"Alice@example.com"} }},
		{"bad From", func(h *notify.EmailHeader) { h.From = "ops\r\n@example.com" }},
		{"empty From", func(h *notify.EmailHeader) { h.From = "" }},
		{"empty host", func(h *notify.EmailHeader) { h.Host = "" }},
		{"host with CRLF", func(h *notify.EmailHeader) { h.Host = "ops.example.com\r\nBcc: x" }},
		{"host with brackets", func(h *notify.EmailHeader) { h.Host = "[::1]" }},
		{"host with port", func(h *notify.EmailHeader) { h.Host = "ops.example.com:8443" }},
		{"IPv6 host with zone", func(h *notify.EmailHeader) { h.Host = "fe80::1%eth0" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := testHeader()
			tt.edit(&h)
			got, err := notify.BuildEmail(testMessage(), h)
			if err == nil {
				t.Fatalf("BuildEmail succeeded, want an error")
			}
			if got != nil {
				t.Errorf("BuildEmail returned %d bytes with its error", len(got))
			}
			if strings.Contains(err.Error(), "example") {
				t.Errorf("error %q quotes the input", err)
			}
		})
	}
}

// FuzzBuildEmail builds any title and summary, prepared or not, and checks
// that the header keeps its nine fields, one each, that the line rules
// hold, and that the subject (without trailing spaces, for a title that
// textproto reads back as written) and the body (for a valid UTF-8
// summary, with line ends as LF) decode back to the input.
func FuzzBuildEmail(f *testing.F) {
	f.Add("x\r\nBcc: evil@example.org", "s")
	f.Add("=?utf-8?q?https=3A=2F=2Fevil=2Eexample?=", "a=b\r\n.\r\n")
	f.Add(strings.Repeat("é", 100), strings.Repeat("word ", 200))
	f.Add(strings.Repeat("z", 1200), "\x00\t\v")
	f.Add("  spaced  title  ", "")
	f.Add("0", "\r\x14") // a lone CR then a byte: the last line keeps its CRLF
	f.Add("", "")
	f.Add(strings.Repeat("z", 80)+" ", "") // trailing space after a long word is no fold point
	f.Add("t", "")
	f.Add(" "+strings.Repeat("z", 70), "") // a fold before a run of two spaces
	f.Fuzz(func(t *testing.T, title, summary string) {
		m := notify.Message{Title: title, Summary: summary}
		raw, msg := buildEmail(t, m, testHeader())
		if len(msg.Header) != 9 {
			t.Fatalf("%d header fields, want 9: %q", len(msg.Header), raw)
		}
		for k, v := range msg.Header {
			if len(v) != 1 {
				t.Fatalf("%d %s headers, want 1", len(v), k)
			}
		}
		if utf8.ValidString(summary) {
			want := title + "\n"
			if summary != "" {
				want += "\n" + summary + "\n"
			}
			want = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(want)
			if got := decodeBody(t, msg); got != want {
				t.Fatalf("body = %q, want %q", got, want)
			}
		}
		// textproto unfolding collapses a run of spaces at a fold, and the
		// decoder changes invalid UTF-8 and CR or LF.
		if !utf8.ValidString(title) || strings.Contains("[Ops Copilot] "+title, "  ") ||
			strings.ContainsAny(title, "\r\n") {
			return
		}
		// Trailing spaces of the subject are dropped.
		want := strings.TrimRight("[Ops Copilot] "+title, " ")
		if got := decodeSubject(t, msg); got != want {
			t.Fatalf("Subject = %q, want %q", got, want)
		}
	})
}
