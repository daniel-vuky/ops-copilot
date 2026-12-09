package manifest

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestTextReader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		oneByte bool
		want    string
		reason  string // ParseError reason wanted, or ""
	}{
		{name: "plain", in: "abc\r\ndef", want: "abc\r\ndef"},
		{name: "BOM dropped", in: "\uFEFF{}", want: "{}"},
		{name: "BOM dropped one byte at a time", in: "\uFEFF{}", oneByte: true, want: "{}"},
		{name: "only a BOM", in: "\uFEFF", want: ""},
		{name: "BOM kept past the start", in: "a\uFEFF", want: "a\uFEFF"},
		{name: "runes split across reads", in: "ađ€𝒳z", oneByte: true, want: "ađ€𝒳z"},
		{name: "replacement character is valid", in: "\uFFFD", want: "\uFFFD"},
		{name: "ends inside a rune", in: "ab\xe2\x82", reason: stacks.ReasonNotUTF8},
		{name: "ends inside a rune one byte at a time", in: "ab\xe2\x82", oneByte: true, reason: stacks.ReasonNotUTF8},
		{name: "partial BOM", in: "\xef\xbb", reason: stacks.ReasonNotUTF8},
		{name: "invalid byte", in: "ab\xffcd", reason: stacks.ReasonNotUTF8},
		{name: "UTF-16 LE", in: "\xff\xfe{\x00}\x00", reason: stacks.ReasonNotUTF8},
		{name: "encoded surrogate", in: "\xed\xa0\x80", reason: stacks.ReasonNotUTF8},
		{name: "overlong", in: "\xc0\xaf", reason: stacks.ReasonNotUTF8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var src io.Reader = strings.NewReader(tt.in)
			if tt.oneByte {
				src = iotest.OneByteReader(src)
			}
			got, err := io.ReadAll(newTextReader(src))
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("read %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTextReaderPassesReadErrorsThrough(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("read failed")
	got, err := io.ReadAll(newTextReader(&failingReader{s: "abc", err: sentinel}))
	if err != sentinel { //nolint:errorlint // passed through unchanged, not wrapped
		t.Fatalf("err = %v, want the sentinel unchanged", err)
	}
	if string(got) != "abc" {
		t.Fatalf("read %q before the error, want %q", got, "abc")
	}
}

func TestTextReaderIsValidPerIotest(t *testing.T) {
	t.Parallel()

	in := "\uFEFF" + strings.Repeat("ađ€𝒳", 5000)
	want := in[len("\uFEFF"):]
	if err := iotest.TestReader(newTextReader(strings.NewReader(in)), []byte(want)); err != nil {
		t.Fatal(err)
	}
}

// emptyReader returns 0, nil forever.
type emptyReader struct{ calls int }

func (e *emptyReader) Read([]byte) (int, error) {
	e.calls++
	return 0, nil
}

func TestTextReaderStopsWithoutProgress(t *testing.T) {
	t.Parallel()

	src := &emptyReader{}
	_, err := newTextReader(src).Read(make([]byte, 16))
	if !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("err = %v, want io.ErrNoProgress", err)
	}
	if src.calls > 100 {
		t.Fatalf("%d reads before giving up, want at most 100", src.calls)
	}

	_, err = New().Parse(stacks.PackageJSON, &emptyReader{})
	wantReason(t, err, stacks.ReasonInternal)
}
