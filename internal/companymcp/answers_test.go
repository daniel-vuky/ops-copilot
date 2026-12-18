package companymcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// resultMax is what Toolset.Call shows of an answer (ADR 0021 decision 2).
const resultMax = 32_000

// prose returns n characters of text the filter leaves alone.
func prose(n int) string {
	const line = "the zebra reads a line of code é\n"
	return string([]rune(strings.Repeat(line, n/10+1))[:n])
}

func TestRender(t *testing.T) {
	image, link := Item{Kind: ItemImage}, Item{Kind: ItemLink}
	text := func(s string) Item { return Item{Kind: ItemText, Text: s} }
	tests := []struct {
		name   string
		answer Answer
		want   string
		isJSON bool
	}{
		{"text", textAnswer("one"), "one", false},
		{"several texts", textAnswer("one", "two"), "one\ntwo", false},
		{"text and others", Answer{Items: []Item{image, text("one"), link}}, textImage + "\none\n" + textLink, false},
		{"audio and binary", Answer{Items: []Item{{Kind: ItemAudio}, {Kind: ItemBinary}}}, textAudio + "\n" + textBinary, false},
		{"JSON object in text", textAnswer(" \n{\"a\": 1}\n"), " \n{\"a\": 1}\n", true},
		{"JSON array in text", textAnswer(`[1]`), `[1]`, true},
		{"JSON string in text", textAnswer(`"a"`), `"a"`, false},
		{"JSON number in text", textAnswer(`12`), `12`, false},
		{"like JSON", textAnswer(`{"a": 1`), `{"a": 1`, false},
		{"two JSON values in one text", textAnswer(`{"a":1}{"a":2}`), `{"a":1}{"a":2}`, false},
		{"several JSON texts", textAnswer(`{"a":1}`, `{"a":2}`), "{\"a\":1}\n{\"a\":2}", false},
		{"JSON in text beside an image", Answer{Items: []Item{text(`{"a":1}`), image}}, "{\"a\":1}\n" + textImage, false},
		{"structured only", Answer{Structured: json.RawMessage(`{"a":1}`)}, `{"a":1}`, true},
		{"structured and text", Answer{Items: []Item{text("one")}, Structured: json.RawMessage(`{"a":1}`)}, "one", false},
		{"structured and image", Answer{Items: []Item{image}, Structured: json.RawMessage(`{"a":1}`)}, `{"a":1}`, true},
		{"structured and a blank text", Answer{Items: []Item{text(" ")}, Structured: json.RawMessage(`{"a":1}`)}, `{"a":1}`, true},
		{"nothing", Answer{}, textNothing, false},
		{"empty text", textAnswer(""), textNothing, false},
		{"blank texts", textAnswer(" ", "\n"), textNothing, false},
		{"blank text and image", Answer{Items: []Item{text(""), image}}, textImage, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, isJSON := render(tt.answer)
			if got != tt.want || isJSON != tt.isJSON {
				t.Errorf("render() = %q, %v, want %q, %v", got, isJSON, tt.want, tt.isJSON)
			}
		})
	}
}

// TestFixedTextsPassTheFilter checks that the filter leaves every fixed text of
// an answer as it is, since they are filtered with the answer.
func TestFixedTextsPassTheFilter(t *testing.T) {
	for _, text := range []string{
		textImage, textAudio, textBinary, textLink, textNothing, textRefused, textNeedsInput, textRateLimit,
		textAnswerLarge, textPastEnd, textNoPart, textNotOffered, textNoProject, goesOn(2147483647),
	} {
		if got, err := filtered(text, false); err != nil || got != text {
			t.Errorf("filtered(%q) = %q, %v", text, got, err)
		}
	}
}

func TestFiltered(t *testing.T) {
	const sha = "3f9a1c7be2d04856a7c1f03b9e6d284511aa22bb"
	tests := []struct {
		name, in string
		isJSON   bool
		want     string
	}{
		{"text", "token " + madeUpToken() + " end", false, "token [REDACTED:github_token] end"},
		// As text, the escape would end the value and leave the rest of it.
		{"JSON escapes", `{"note": "password=correct-zebra"}`, true, `{"note":"password=[REDACTED:secret]"}`},
		{"JSON key", `{"password": "a\"b c", "max_tokens": 12}`, true, `{"password":"[REDACTED:secret]","max_tokens":12}`},
		{"commit in text", sha, false, sha},
		{"commit in JSON", `{"sha":"` + sha + `"}`, true, `{"sha":"` + sha + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := filtered(tt.in, tt.isJSON); err != nil || got != tt.want {
				t.Errorf("filtered() = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
	for _, isJSON := range []bool{false, true} {
		got, err := filtered(`"`+strings.Repeat("a", secretfilter.MaxInput)+`"`, isJSON)
		if got != "" || !errors.Is(err, secretfilter.ErrInput) {
			t.Errorf("filtered() over the bound = %.20q, %v, want ErrInput", got, err)
		}
	}
}

// pages reads whole in parts as Claude does and returns them. It checks what
// holds for every part: what Toolset.Call shows of it is not cut and keeps its
// last line.
func pages(t *testing.T, whole string) []string {
	t.Helper()
	var parts []string
	for offset := 0; ; {
		part, next, err := page(whole, offset)
		if err != nil {
			t.Fatalf("page(%d) error = %v", offset, err)
		}
		if n := utf8.RuneCountInString(part); n == 0 || n > pageChars {
			t.Fatalf("page(%d) gave %d characters", offset, n)
		}
		parts = append(parts, part)
		line := ""
		if next > 0 {
			line = goesOn(next)
		}
		shown, err := filtered(part+line, false)
		if err != nil {
			t.Fatal(err)
		}
		if n := utf8.RuneCountInString(shown); n > resultMax || !strings.HasSuffix(shown, line) {
			t.Errorf("Toolset.Call shows %d characters of page(%d), ending %q", n, offset, shown[max(0, len(shown)-120):])
		}
		if next == 0 {
			return parts
		}
		if want := offset + utf8.RuneCountInString(part); next != want {
			t.Fatalf("page(%d) next = %d, want %d", offset, next, want)
		}
		offset = next
	}
}

func TestPage(t *testing.T) {
	var numbers strings.Builder // JSON numbers that the filter masks in text only
	for i := range 3000 {
		fmt.Fprintf(&numbers, `{"max_tokens":%d},`, i%10)
	}
	tests := []struct {
		name, whole string
		parts       int // 0 for any number over 1
	}{
		{"one character more than a part", prose(pageChars + 1), 2},
		{"exactly two parts", prose(2 * pageChars), 2},
		{"three parts", prose(2*pageChars + 1), 3},
		{"markers", strings.Repeat("a [REDACTED:github_token] b\n", 4000), 0},
		{"numbers the second filter masks", `[` + strings.TrimSuffix(numbers.String(), ",") + `]`, 0},
		{"numbers at the start only", `[` + numbers.String() + `"` + prose(60_000) + `"]`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parts := pages(t, tt.whole)
			if got := strings.Join(parts, ""); got != tt.whole {
				t.Errorf("the %d parts do not join to the whole", len(parts))
			}
			if len(parts) < 2 || tt.parts > 0 && len(parts) != tt.parts {
				t.Errorf("%d parts, want %d", len(parts), tt.parts)
			}
		})
	}
}

// TestPageKeepsItsLastLine puts the name of a secret at the end of a part, so
// that a filter of the reply could take the last line for the secret.
func TestPageKeepsItsLastLine(t *testing.T) {
	for _, name := range []string{"password=", "password: ", `"password":`, "Authorization: Bearer ", "Cookie: ", "password:\n", `"password":"`} {
		t.Run(name, func(t *testing.T) {
			const marker = "[REDACTED:secret]"
			head := prose(pageChars-len(name)-1) + "\n" + name
			whole := head + marker + "\n" + prose(100)
			parts := pages(t, whole)
			if got := strings.Join(parts, ""); got != whole {
				t.Error("the parts do not join to the whole")
			}
			for _, part := range parts {
				if strings.Count(part, "[REDACTED") != strings.Count(part, marker) {
					t.Errorf("a part splits the marker: %q", part[max(0, len(part)-40):])
				}
			}
		})
	}
}

func TestPageOffset(t *testing.T) {
	const marker = "[REDACTED:secret]"
	whole := "ab é" + marker + "cd"
	tests := []struct {
		name   string
		offset int
		want   string
	}{
		{"start", 0, whole},
		{"characters, not bytes", 4, marker + "cd"},
		{"inside a marker goes back before it", 9, marker + "cd"},
		{"after the marker", 4 + len(marker), "cd"},
		{"last character", 5 + len(marker), "d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			part, next, err := page(whole, tt.offset)
			if part != tt.want || next != 0 || err != nil {
				t.Errorf("page(%d) = %q, %d, %v, want %q", tt.offset, part, next, err, tt.want)
			}
		})
	}
	for _, offset := range []int{6 + len(marker), 7 + len(marker), 2147483647} {
		part, next, err := page(whole, offset)
		if part != "" || next != 0 {
			t.Errorf("page(%d) = %q, %d beside its error", offset, part, next)
		}
		wantUserError(t, Reply{}, err, textPastEnd)
	}
}

// TestReplyOpenQuote reads JSON answers whose strings hold the name of a secret
// and a quote that nothing closes. Toolset.Call filters a part as text, so the
// value then runs on over the rest of the part and takes its last line.
func TestReplyOpenQuote(t *testing.T) {
	long := prose(46_000)
	hits := func(snippets ...string) string {
		type hit struct {
			Path    string `json:"path"`
			Snippet string `json:"snippet"`
		}
		var doc struct {
			Hits []hit `json:"hits"`
		}
		for _, snippet := range snippets {
			doc.Hits = append(doc.Hits, hit{Path: "config.py", Snippet: snippet})
		}
		return asJSON(t, doc)
	}
	many := slices.Repeat([]string{"api_key = 'abc"}, 30)
	tests := []struct{ name, answer string }{
		{"near the start", hits("api_key = 'abc", long)},
		{"after 9,000 characters", hits(prose(9_000), "api_key = 'abc", long)},
		{"in a later part", hits(prose(40_000), "api_key = 'abc", long)},
		{"nothing after the quote", hits("token: '", long)},
		{"double quote", hits(`api_key = "abc`, long)},
		{"many", hits(append(many, long)...)},
		{"after numbers that grow", `{"n":[` + strings.Repeat(`{"max_tokens":1},`, 600) + `0],` + strings.TrimPrefix(hits(append(many, long)...), "{")},
		{"between numbers that grow", `[` + strings.Repeat(strings.Repeat(`{"max_tokens":1},`, 900)+`"api_key = 'abc",`, 4) + `0]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			whole, err := filtered(tt.answer, json.Valid([]byte(tt.answer)))
			if err != nil {
				t.Fatal(err)
			}
			var joined strings.Builder
			count, offset := 0, 0
			for more := true; more; count++ {
				got, err := reply(textAnswer(tt.answer), offset)
				if err != nil {
					t.Fatalf("reply() at %d error = %v", offset, err)
				}
				shown, err := filtered(got.Text, false)
				if err != nil {
					t.Fatal(err)
				}
				var part string
				part, _, more = strings.Cut(got.Text, "\n[The result goes on.")
				joined.WriteString(part)
				offset += utf8.RuneCountInString(part)
				if n := utf8.RuneCountInString(shown); n > resultMax || more && !strings.HasSuffix(shown, goesOn(offset)) {
					t.Fatalf("the part before %d shows %d characters, ending %q", offset, n, shown[max(0, len(shown)-120):])
				}
			}
			if joined.String() != whole {
				t.Error("the parts do not join to the filtered whole")
			}
			t.Logf("%d parts of %d characters", count, offset)
		})
	}
}

// TestPageFromAnywhere checks that no place to start a part is a dead end for
// the shapes of TestReplyOpenQuote.
func TestPageFromAnywhere(t *testing.T) {
	for _, unit := range []string{
		`{"snippet":"api_key = 'abc"},`, `"token: '",`, `"key = \"abc",`, `{"password":"[REDACTED:secret]"},`,
		`"api_key = 'abc","it's",`,
	} {
		whole := strings.Repeat(unit, 40_000/len(unit))
		for offset := range len(unit) {
			part, next, err := page(whole, offset)
			if err != nil {
				t.Errorf("page(%q…, %d) error = %v", unit, offset, err)
				continue
			}
			shown, err := filtered(part+goesOn(next), false)
			if err != nil || next == 0 || !strings.HasSuffix(shown, goesOn(next)) {
				t.Errorf("page(%q…, %d) next = %d, %v, and loses its last line", unit, offset, next, err)
			}
		}
	}
}

// TestPageGivesUp checks the end of a part that cannot be shown: a match that
// starts with it and takes the last line. No filtered answer has that form.
func TestPageGivesUp(t *testing.T) {
	part, next, err := page("-----BEGIN "+"PRIVATE KEY-----\n"+prose(pageChars), 0)
	if part != "" || next != 0 {
		t.Errorf("page() = %.40q, %d beside its error", part, next)
	}
	wantUserError(t, Reply{}, err, textNoPart)
}

// TestCutPartFilterFails checks that the error of the filter comes through
// without a part.
func TestCutPartFilterFails(t *testing.T) {
	part, more, err := cutPart(prose(100), 0, func(string, secretfilter.Options) (*secretfilter.View, error) {
		return nil, secretfilter.ErrInternal
	})
	if part != "" || more || !errors.Is(err, secretfilter.ErrInternal) {
		t.Errorf("cutPart() = %q, %v, %v, want ErrInternal", part, more, err)
	}
}
