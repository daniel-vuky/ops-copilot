package extractor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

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
			want:  `{"pages":[{"title":"","text":"# Runbook <b>&</b>\nline two\n"}]}` + "\n",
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
