package knowledge_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func TestTypeFromName(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		raw  string
		want knowledge.Type
	}{
		{"a.MD", knowledge.TypeMarkdown},
		{"b.markdown", knowledge.TypeMarkdown},
		{"b.MarkDown", knowledge.TypeMarkdown},
		{"c.PDF", knowledge.TypePDF},
		{"d.docx", knowledge.TypeDOCX},
		{"e.DrawIO", knowledge.TypeDrawio},
		{"run.book.v2.md", knowledge.TypeMarkdown},
		{".md", knowledge.TypeMarkdown},
		// The type is read before the name is cleaned or cut.
		{"bad\x00name.pdf", knowledge.TypePDF},
		{strings.Repeat("é", 300) + ".docx", knowledge.TypeDOCX},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.raw, func(t *testing.T) {
			t.Parallel()
			got, err := knowledge.TypeFromName(tt.raw)
			if err != nil {
				t.Fatalf("TypeFromName(%q): unexpected error: %v", tt.raw, err)
			}
			if got != tt.want {
				t.Errorf("TypeFromName(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}

	refused := []struct {
		raw  string
		want error
	}{
		{"f.txt", knowledge.ErrUnsupportedType},
		{"noext", knowledge.ErrUnsupportedType},
		{"trailing.", knowledge.ErrUnsupportedType},
		{"a.md ", knowledge.ErrUnsupportedType},
		{"a.md\x00", knowledge.ErrUnsupportedType},
		{"a.md.exe", knowledge.ErrUnsupportedType},
		{"a.docm", knowledge.ErrUnsupportedType},
		{"dir.md/file", knowledge.ErrUnsupportedType},
		// U+212A KELVIN SIGN folds to "k" in Unicode, not in ASCII.
		{"a.marKdown", knowledge.ErrUnsupportedType},
		{"", knowledge.ErrBadRequest},
	}
	for _, tt := range refused {
		t.Run("bad "+tt.raw, func(t *testing.T) {
			t.Parallel()
			got, err := knowledge.TypeFromName(tt.raw)
			if !errors.Is(err, tt.want) {
				t.Fatalf("TypeFromName(%q) = %q, %v; want %v", tt.raw, got, err, tt.want)
			}
			if got != "" {
				t.Errorf("TypeFromName(%q) type = %q, want empty", tt.raw, got)
			}
		})
	}
}

func TestCleanName(t *testing.T) {
	t.Parallel()

	// 100 three-byte runes: 300 bytes, cut to 85 runes (255 bytes).
	euro300 := strings.Repeat("€", 100)
	// One ASCII byte then 150 two-byte runes: 301 bytes, cut to 1 + 127×2 =
	// 255 bytes.
	mixed := "x" + strings.Repeat("é", 150)
	// 254 ASCII bytes then a four-byte rune: the rune does not fit.
	edge := strings.Repeat("a", 254) + "😀"

	accepted := []struct {
		name, raw, want string
	}{
		{"plain", "runbook.md", "runbook.md"},
		{"spaces kept", "  my notes.md ", "  my notes.md "},
		{"control characters removed", "a\x00b\tc\nd\re\x1bf\x7fg\u0085h\u009fi.md", "abcdefghi.md"},
		{"unicode kept", "Sổ tay vận hành.pdf", "Sổ tay vận hành.pdf"},
		{"exactly 255 bytes", strings.Repeat("a", 255), strings.Repeat("a", 255)},
		{"300 three-byte bytes cut", euro300, strings.Repeat("€", 85)},
		{"mixed cut", mixed, "x" + strings.Repeat("é", 127)},
		{"four-byte rune at the edge dropped", edge, strings.Repeat("a", 254)},
		{"cut after removal", "\x00\x01" + strings.Repeat("b", 260), strings.Repeat("b", 255)},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := knowledge.CleanName(tt.raw)
			if err != nil {
				t.Fatalf("CleanName: unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("CleanName = %q (%d bytes), want %q (%d bytes)", got, len(got), tt.want, len(tt.want))
			}
			if len(got) > 255 || !utf8.ValidString(got) {
				t.Errorf("CleanName = %d bytes, valid UTF-8 %v; want at most 255 valid bytes", len(got), utf8.ValidString(got))
			}
		})
	}

	refused := []struct {
		name, raw string
	}{
		{"empty", ""},
		{"only control characters", "\x00\x01\n\t\x7f"},
		{"invalid UTF-8", "bad\xffname.md"},
		{"truncated rune", "name\xe2\x82.md"},
		{"surrogate half", "name\xed\xa0\x80.md"},
	}
	for _, tt := range refused {
		t.Run("bad "+tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := knowledge.CleanName(tt.raw)
			if !errors.Is(err, knowledge.ErrBadRequest) {
				t.Fatalf("CleanName(%q) = %q, %v; want ErrBadRequest", tt.raw, got, err)
			}
			if got != "" {
				t.Errorf("CleanName(%q) name = %q, want empty", tt.raw, got)
			}
		})
	}
}
