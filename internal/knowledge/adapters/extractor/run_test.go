package extractor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// stubType is a parser type registered only in this test binary. It records
// its input in stubData and stubMax and returns stubPages and stubErr, so
// tests that use it do not run in parallel.
const stubType = "teststub"

var (
	stubPages []Page
	stubErr   error
	stubData  []byte
	stubMax   int64
)

func init() {
	Register(stubType, func(data []byte, maxText int64) ([]Page, error) {
		stubData, stubMax = data, maxText
		return stubPages, stubErr
	})
	Register(panicType, func(data []byte, _ int64) ([]Page, error) {
		panic("parser crashed on: " + string(data))
	})
}

// String formats h as {offset level "title"}, so that pages print with %q
// in test messages.
func (h Heading) String() string {
	return fmt.Sprintf("{%d %d %q}", h.Offset, h.Level, h.Title)
}

// panicType is a parser type registered only in this test binary. It panics
// with the file's content.
const panicType = "testpanic"

// useStub makes the stub parser return pages and err for one test.
func useStub(t *testing.T, pages []Page, err error) {
	t.Helper()
	stubPages, stubErr = pages, err
	t.Cleanup(func() { stubPages, stubErr, stubData, stubMax = nil, nil, nil, 0 })
}

// runWith runs Run with stdin and args and returns its status, stdout and
// stderr.
func runWith(stdin io.Reader, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(stdin, &stdout, &stderr, args)
	return code, stdout.String(), stderr.String()
}

// checkRefused fails the test unless the run exited 3 with exactly reason
// as one line on stderr and nothing on stdout.
func checkRefused(t *testing.T, code int, stdout, stderr, reason string) {
	t.Helper()
	if code != 3 {
		t.Errorf("Run() = %d, want 3 (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want it empty", stdout)
	}
	if want := reason + "\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestRunMarkdown(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "text without HTML escaping",
			input: "# Runbook <b>&</b>\nline two\n",
			want: `{"pages":[{"title":"","text":"# Runbook <b>&</b>\nline two\n",` +
				`"headings":[{"offset":0,"level":1,"title":"Runbook <b>&</b>"}]}]}` + "\n",
		},
		{
			name:  "empty file gives one empty page",
			input: "",
			want:  `{"pages":[{"title":"","text":""}]}` + "\n",
		},
		{
			name:  "non-ASCII UTF-8",
			input: "Xin chào – ✓",
			want:  `{"pages":[{"title":"","text":"Xin chào – ✓"}]}` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runWith(strings.NewReader(tt.input), "markdown", "100")
			if code != 0 {
				t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
			}
			if stdout != tt.want {
				t.Errorf("stdout = %q, want %q", stdout, tt.want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want it empty", stderr)
			}
		})
	}
}

func TestRunMarkdownRefused(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "invalid UTF-8", input: "ok \xff\xfe bytes"},
		{name: "truncated rune", input: "caf\xc3"},
		{name: "NUL byte", input: "a\x00b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runWith(strings.NewReader(tt.input), "markdown", "100")
			checkRefused(t, code, stdout, stderr, "cannot be parsed")
		})
	}
}

// countingReader yields 'a' forever and counts the bytes it hands out.
type countingReader struct{ n int64 }

func (c *countingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	c.n += int64(len(p))
	return len(p), nil
}

func TestRunStdinBound(t *testing.T) {
	t.Run("file over the limit is refused after max+1 bytes", func(t *testing.T) {
		src := &countingReader{}
		code, stdout, stderr := runWith(io.LimitReader(src, 1<<20), "markdown", "10")
		checkRefused(t, code, stdout, stderr, "text too large")
		if src.n > 11 {
			t.Errorf("read %d bytes of stdin, want at most 11", src.n)
		}
	})
	t.Run("file of exactly the limit passes", func(t *testing.T) {
		code, stdout, stderr := runWith(strings.NewReader(strings.Repeat("a", 10)), "markdown", "10")
		if code != 0 {
			t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
		}
		if want := `{"pages":[{"title":"","text":"aaaaaaaaaa"}]}` + "\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})
	t.Run("the bound applies before the parser", func(t *testing.T) {
		useStub(t, []Page{{Text: "x"}}, nil)
		code, stdout, stderr := runWith(strings.NewReader("12345"), stubType, "4")
		checkRefused(t, code, stdout, stderr, "text too large")
	})
}

func TestRunTextLimit(t *testing.T) {
	t.Run("titles and text at the limit pass", func(t *testing.T) {
		useStub(t, []Page{{Title: "ab", Text: "c"}, {Text: "d"}}, nil)
		code, stdout, stderr := runWith(strings.NewReader(""), stubType, "4")
		if code != 0 {
			t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
		}
		if want := `{"pages":[{"title":"ab","text":"c"},{"title":"","text":"d"}]}` + "\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})
	t.Run("titles count toward the limit", func(t *testing.T) {
		useStub(t, []Page{{Title: "ab", Text: "c"}, {Title: "d", Text: "e"}}, nil)
		code, stdout, stderr := runWith(strings.NewReader(""), stubType, "4")
		checkRefused(t, code, stdout, stderr, "text too large")
	})
	t.Run("text is measured after invalid UTF-8 is replaced", func(t *testing.T) {
		// One invalid byte becomes U+FFFD, three bytes in UTF-8.
		useStub(t, []Page{{Text: "\xff"}}, nil)
		code, stdout, stderr := runWith(strings.NewReader(""), stubType, "2")
		checkRefused(t, code, stdout, stderr, "text too large")
	})
}

func TestRunPageLimit(t *testing.T) {
	t.Run("MaxPages pages pass", func(t *testing.T) {
		useStub(t, make([]Page, knowledge.MaxPages), nil)
		code, _, stderr := runWith(strings.NewReader(""), stubType, "100")
		if code != 0 {
			t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
		}
	})
	t.Run("one more page is refused", func(t *testing.T) {
		useStub(t, make([]Page, knowledge.MaxPages+1), nil)
		code, stdout, stderr := runWith(strings.NewReader(""), stubType, "100")
		checkRefused(t, code, stdout, stderr, "too many pages")
	})
}

func TestRunCleansPages(t *testing.T) {
	tests := []struct {
		name  string
		pages []Page
		want  string
	}{
		{
			name:  "NUL characters are dropped",
			pages: []Page{{Title: "t\x00i", Text: "a\x00b\x00"}},
			want:  `{"pages":[{"title":"ti","text":"ab"}]}`,
		},
		{
			name:  "invalid UTF-8 is replaced",
			pages: []Page{{Title: "\xc3", Text: "ok\xff\xfe"}},
			want:  "{\"pages\":[{\"title\":\"\uFFFD\",\"text\":\"ok\uFFFD\"}]}",
		},
		{
			name:  "no pages is an empty list",
			pages: nil,
			want:  `{"pages":[]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useStub(t, tt.pages, nil)
			code, stdout, stderr := runWith(strings.NewReader(""), stubType, "100")
			if code != 0 {
				t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
			}
			if stdout != tt.want+"\n" {
				t.Errorf("stdout = %q, want %q", stdout, tt.want+"\n")
			}
		})
	}
}

func TestRunParserErrors(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		reason string
	}{
		{"text too large", fmt.Errorf("pdf: page 3: %w", knowledge.ErrTextTooLarge), "text too large"},
		{"too many pages", fmt.Errorf("drawio: %w", knowledge.ErrTooManyPages), "too many pages"},
		{"unparseable", knowledge.ErrUnparseable, "cannot be parsed"},
		{"any other error", errors.New("secret <file> content"), "cannot be parsed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			useStub(t, []Page{{Text: "x"}}, tt.err)
			code, stdout, stderr := runWith(strings.NewReader(""), stubType, "100")
			checkRefused(t, code, stdout, stderr, tt.reason)
		})
	}
}

func TestRunBadArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"no limit", []string{"markdown"}},
		{"extra argument", []string{"markdown", "100", "x"}},
		{"zero limit", []string{"markdown", "0"}},
		{"negative limit", []string{"markdown", "-1"}},
		{"limit not a number", []string{"markdown", "1e3"}},
		{"limit with sign", []string{"markdown", "+100"}},
		{"limit with space", []string{"markdown", " 100"}},
		{"empty limit", []string{"markdown", ""}},
		{"limit that overflows the bound", []string{"markdown", "9223372036854775807"}},
		{"limit out of range", []string{"markdown", "9223372036854775808"}},
		{"unknown type", []string{"nosuch", "100"}},
		{"type with other case", []string{"Markdown", "100"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &countingReader{}
			code, stdout, stderr := runWith(src, tt.args...)
			if code != 2 {
				t.Errorf("Run() = %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want it empty", stdout)
			}
			if want := "usage: ops-copilot extract <type> <max text bytes>\n"; stderr != want {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
			if src.n != 0 {
				t.Errorf("read %d bytes of stdin, want none", src.n)
			}
		})
	}
}

// errReader fails every read.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken pipe") }

// errWriter fails every write.
type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestRunIOErrors(t *testing.T) {
	t.Run("stdin read error", func(t *testing.T) {
		code, stdout, _ := runWith(errReader{}, "markdown", "100")
		if code != 1 {
			t.Errorf("Run() = %d, want 1", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want it empty", stdout)
		}
	})
	t.Run("stdout write error", func(t *testing.T) {
		var stderr bytes.Buffer
		if code := Run(strings.NewReader("x"), errWriter{}, &stderr, []string{"markdown", "100"}); code != 1 {
			t.Errorf("Run() = %d, want 1", code)
		}
	})
}

func TestRegisterPanics(t *testing.T) {
	tests := []struct {
		name string
		typ  string
		fn   ParseFunc
	}{
		{"duplicate type", "markdown", parseMarkdown},
		{"nil parser", "newtype", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Register did not panic")
				}
			}()
			Register(tt.typ, tt.fn)
		})
	}
	if _, ok := lookup("newtype"); ok {
		t.Error("a nil parser was registered")
	}
}

func TestParseMarkdownLimit(t *testing.T) {
	// Run bounds stdin first; the parser keeps its own bound for direct use.
	_, err := parseMarkdown([]byte("12345"), 4)
	if !errors.Is(err, knowledge.ErrTextTooLarge) {
		t.Errorf("parseMarkdown() error = %v, want ErrTextTooLarge", err)
	}
}

func TestRunRecoversParserPanic(t *testing.T) {
	const secret = "password=hunter2 <script>"
	code, stdout, stderr := runWith(strings.NewReader(secret), panicType, "100")
	checkRefused(t, code, stdout, stderr, "cannot be parsed")
	if strings.Contains(stdout+stderr, "hunter2") || strings.Contains(stdout+stderr, "crashed") {
		t.Errorf("output quotes the panic: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestRunPassesFileBytes(t *testing.T) {
	useStub(t, []Page{{Text: "x"}}, nil)
	code, _, stderr := runWith(strings.NewReader("file bytes"), stubType, "100")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
	if string(stubData) != "file bytes" || stubMax != 100 {
		t.Errorf("parser got (%q, %d), want (%q, 100)", stubData, stubMax, "file bytes")
	}
}

func TestCleanKeepsHeadingOffsets(t *testing.T) {
	long := strings.Repeat("é", knowledge.MaxHeadingTitle) // 2,000 bytes
	tests := []struct {
		name     string
		page     Page
		wantText string
		want     []Heading
	}{
		{
			name:     "NUL before a heading",
			page:     Page{Text: "a\x00\n# H\n", Headings: []Heading{{3, 1, "H"}}},
			wantText: "a\n# H\n",
			want:     []Heading{{2, 1, "H"}},
		},
		{
			name:     "heading on a dropped NUL moves to what follows",
			page:     Page{Text: "a\n\x00# H", Headings: []Heading{{2, 1, "H"}}},
			wantText: "a\n# H",
			want:     []Heading{{2, 1, "H"}},
		},
		{
			name:     "invalid run before a heading",
			page:     Page{Text: "\xff\xfe\n# H", Headings: []Heading{{3, 1, "H"}}},
			wantText: "�\n# H",
			want:     []Heading{{4, 1, "H"}},
		},
		{
			name:     "heading inside an invalid run moves to its start",
			page:     Page{Text: "a\xff\xfe# H", Headings: []Heading{{2, 1, "H"}}},
			wantText: "a�# H",
			want:     []Heading{{1, 1, "H"}},
		},
		{
			name:     "NUL inside an invalid run keeps one replacement",
			page:     Page{Text: "\xff\x00\xfe# H", Headings: []Heading{{3, 1, "H"}}},
			wantText: "�# H",
			want:     []Heading{{3, 1, "H"}},
		},
		{
			name:     "heading inside a character is dropped",
			page:     Page{Text: "é# H", Headings: []Heading{{1, 1, "H"}}},
			wantText: "é# H",
			want:     nil,
		},
		{
			name:     "offset at the end is kept, past it dropped",
			page:     Page{Text: "ab", Headings: []Heading{{2, 1, "E"}, {3, 1, "X"}}},
			wantText: "ab",
			want:     []Heading{{2, 1, "E"}},
		},
		{
			name:     "negative and repeated offsets are dropped",
			page:     Page{Text: "abcd", Headings: []Heading{{-1, 1, "N"}, {1, 1, "A"}, {1, 1, "B"}, {0, 1, "C"}, {3, 1, "D"}}},
			wantText: "abcd",
			want:     []Heading{{1, 1, "A"}, {3, 1, "D"}},
		},
		{
			name:     "two offsets made equal by a dropped NUL keep the first",
			page:     Page{Text: "\x00ab", Headings: []Heading{{0, 1, "A"}, {1, 2, "B"}}},
			wantText: "ab",
			want:     []Heading{{0, 1, "A"}},
		},
		{
			name:     "levels below 1 dropped, above 6 become 6",
			page:     Page{Text: "abc", Headings: []Heading{{0, 0, "Z"}, {1, 9, "N"}, {2, 6, "S"}}},
			wantText: "abc",
			want:     []Heading{{1, 6, "N"}, {2, 6, "S"}},
		},
		{
			name: "titles cleaned, trimmed, cut and empty ones dropped",
			page: Page{Text: "abcd", Headings: []Heading{
				{0, 1, " \tT\x00i\xff \n"}, {1, 1, " \x00 "}, {2, 1, "x" + long}, {3, 1, ""},
			}},
			wantText: "abcd",
			want: []Heading{
				{0, 1, "Ti�"}, {2, 1, "x" + strings.Repeat("é", knowledge.MaxHeadingTitle/2-1)},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := clean([]Page{tt.page}, 1000000)
			if err != nil {
				t.Fatalf("clean: %v", err)
			}
			if got[0].Text != tt.wantText {
				t.Errorf("text = %q, want %q", got[0].Text, tt.wantText)
			}
			if !reflect.DeepEqual(got[0].Headings, tt.want) {
				t.Errorf("headings = %+v, want %+v", got[0].Headings, tt.want)
			}
			for _, h := range got[0].Headings {
				if len(h.Title) > knowledge.MaxHeadingTitle || !utf8.ValidString(h.Title) {
					t.Errorf("title %q breaks the rules", h.Title)
				}
			}
		})
	}
}

// TestCleanTextMatchesBefore checks that the offset-keeping clean gives the
// same text as dropping NUL and then replacing invalid UTF-8.
func TestCleanTextMatchesBefore(t *testing.T) {
	inputs := []string{
		"", "plain", "a\x00b", "\xff", "\xff\xfe", "\xff\x00\xfe", "\xc3\x00\xa9", "é\xc3", "�\xff",
		"\xe2\x82", "\xe2\x82\xac", "\xf0\x9f\x98", "a\x00\x00\xffb\x00", "\xed\xa0\x80",
	}
	for _, s := range inputs {
		want := strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
		got, _ := cleanTextOffsets(s, nil)
		if got != want {
			t.Errorf("cleanTextOffsets(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestCleanHeadingsCap(t *testing.T) {
	half := knowledge.MaxHeadings/2 + 1
	page := func() Page {
		hs := make([]Heading, half)
		for i := range hs {
			hs[i] = Heading{Offset: i, Level: 1, Title: "h"}
		}
		return Page{Text: strings.Repeat("x", half), Headings: hs}
	}
	got, err := clean([]Page{page(), page()}, 1<<20)
	if err != nil {
		t.Fatalf("clean: %v", err)
	}
	if n := len(got[0].Headings) + len(got[1].Headings); n != knowledge.MaxHeadings {
		t.Errorf("kept %d headings, want %d", n, knowledge.MaxHeadings)
	}
	if len(got[0].Headings) != half {
		t.Errorf("first page kept %d headings, want %d", len(got[0].Headings), half)
	}
}

func TestRunWritesHeadings(t *testing.T) {
	useStub(t, []Page{{Text: "ab", Headings: []Heading{{1, 2, "B"}}}, {Text: "c"}}, nil)
	code, stdout, stderr := runWith(strings.NewReader(""), stubType, "100")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
	want := `{"pages":[{"title":"","text":"ab","headings":[{"offset":1,"level":2,"title":"B"}]},` +
		`{"title":"","text":"c"}]}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunHeadingTitlesDoNotCountInTheTextLimit(t *testing.T) {
	useStub(t, []Page{{Text: "ab", Headings: []Heading{{0, 1, "a long title"}}}}, nil)
	code, _, stderr := runWith(strings.NewReader(""), stubType, "2")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
}

// FuzzCleanTextOffsets checks cleanTextOffsets against cleanText: the text
// is the same, and each kept offset lies on a character start of it, does
// not go back, and starts the cleaned rest of the original text.
func FuzzCleanTextOffsets(f *testing.F) {
	for _, s := range []string{
		"", "a\x00\n# H", "\xff\xfe\n# H", "\xff\x00\xfe# H", "\xc3\x00\xa9", "é# H", "\xe2\x82a\x00€",
	} {
		f.Add(s, []byte{0, 1, 2, 3})
	}
	f.Fuzz(func(t *testing.T, s string, steps []byte) {
		// Strictly increasing offsets in [0, len(s)] from the steps.
		var offsets []int
		for i, off := 0, -1; i < len(steps); i++ {
			off += int(steps[i]%8) + 1
			if off > len(s) {
				break
			}
			offsets = append(offsets, off)
		}
		in := slices.Clone(offsets)
		text, got := cleanTextOffsets(s, offsets)
		if want := cleanText(s); text != want {
			t.Fatalf("text = %q, want %q", text, want)
		}
		if !slices.Equal(offsets, in) {
			t.Fatalf("offsets modified: %v, was %v", offsets, in)
		}
		if len(got) != len(offsets) {
			t.Fatalf("got %d offsets, want %d", len(got), len(offsets))
		}
		prev := -1
		for i, off := range got {
			if off == -1 {
				continue
			}
			if off < prev || off > len(text) || (off < len(text) && !utf8.RuneStart(text[off])) {
				t.Fatalf("offset %d -> %d breaks the rules in %q (previous %d)", offsets[i], off, text, prev)
			}
			if rest := cleanText(s[offsets[i]:]); text[off:] != rest {
				t.Fatalf("offset %d -> %d: rest %q, want %q", offsets[i], off, text[off:], rest)
			}
			prev = off
		}
	})
}
