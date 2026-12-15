package docstools_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Made-up secrets.
const (
	madeUpPassword = "hunter2-correct-horse"
	madeUpAWSKey   = "AKIAMADEUPMADEUPMADE"
	madeUpPEMBody  = "TUFERS1VUC1OT1QtQS1LRVk\nTk9ULUEtUkVBTC1LRVktQVQtQUxM"
)

var (
	toolOutput = secretfilter.Options{ToolOutput: true}
	madeUpJWT  = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","note":"made up"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"nobody","note":"made up"}`)) + ".bWFkZS11cC1zaWduYXR1cmU"
)

// partJSON is the answer of Filtered.GetDoc, decoded.
type partJSON struct {
	Doc       int64  `json:"doc"`
	Name      string `json:"name"`
	FirstPage int    `json:"first_page"`
	LastPage  int    `json:"last_page"`
	Next      *struct {
		Page   int `json:"page"`
		Offset int `json:"offset"`
	} `json:"next"`
	Sections     []string `json:"sections"`
	MoreSections int      `json:"more_sections"`
	Text         string   `json:"text"`
}

// next returns the start of the next part, or nil.
func (p partJSON) next() *knowledge.TextCursor {
	if p.Next == nil {
		return nil
	}
	return cursor(p.Next.Page, p.Next.Offset)
}

// hitsJSON is the answer of Filtered.SearchDocs, decoded.
type hitsJSON struct {
	Hits []struct {
		Doc     int64   `json:"doc"`
		Page    int     `json:"page"`
		Offset  int     `json:"offset"`
		Name    string  `json:"name"`
		Section *string `json:"section"`
		Snippet string  `json:"snippet"`
	} `json:"hits"`
}

// decode decodes an answer strictly: an unknown member fails the test.
func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v\n%s", err, head(string(raw)))
	}
	return v
}

// secondPass returns raw as Toolset.Call filters it (ADR 0021 decision 2).
func secondPass(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	out, err := secretfilter.JSON(raw, toolOutput)
	if err != nil {
		t.Fatalf("secretfilter.JSON error = %v", err)
	}
	return out
}

// filteredDoc calls Filtered.GetDoc from a start and fails the test on an
// error.
func filteredDoc(t *testing.T, f *fakeDocs, id int64, from *knowledge.TextCursor) json.RawMessage {
	t.Helper()
	in := docstools.GetDocInput{Doc: id}
	if from != nil {
		in.Page, in.Offset = &from.Page, &from.Offset
	}
	raw, err := docstools.NewFiltered(f).GetDoc(context.Background(), in)
	if err != nil {
		t.Fatalf("GetDoc(%d, %+v) error = %v", id, from, err)
	}
	return raw
}

// filteredSearch calls Filtered.SearchDocs and fails the test on an error.
func filteredSearch(t *testing.T, f *fakeDocs) json.RawMessage {
	t.Helper()
	raw, err := docstools.NewFiltered(f).SearchDocs(context.Background(),
		docstools.SearchInput{Query: "words", Limit: ptr(docstools.LimitMax)})
	if err != nil {
		t.Fatalf("SearchDocs error = %v", err)
	}
	return raw
}

// leaks returns a 6-byte piece of one of the secrets that s holds, or "".
func leaks(s string, secrets ...string) string {
	const n = 6
	for _, secret := range secrets {
		for i := 0; i+n <= len(secret); i++ {
			if strings.Contains(s, secret[i:i+n]) {
				return secret[i : i+n]
			}
		}
	}
	return ""
}

// onePage returns text as the only page of a document.
func onePage(text string, hs ...knowledge.Heading) []knowledge.Page {
	return []knowledge.Page{{Number: 1, Text: text, Headings: hs}}
}

func TestFilteredGetDocNoSecretAtAnyOffset(t *testing.T) {
	pages := []knowledge.Page{
		{Number: 1, Text: "Set password=" + madeUpPassword + " in the đĩa file.\n" +
			"-----BEGIN PRIVATE KEY-----\n" + madeUpPEMBody + "\n-----END PRIVATE KEY-----\nThen restart."},
		{Number: 3, Text: "Key " + madeUpAWSKey + " is old.\nSession " + madeUpJWT + " too.\npassword=" + madeUpPassword},
	}
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, pages...)
	for _, p := range pages {
		for at := 0; at <= len(p.Text); at++ {
			if !startsRune(p.Text, at) {
				continue
			}
			raw := string(filteredDoc(t, f, 1, cursor(p.Number, at)))
			// A line break of the key's body is an escape in the answer.
			body := strings.Split(madeUpPEMBody, "\n")
			if got := leaks(raw, madeUpPassword, madeUpAWSKey, madeUpJWT, body[0], body[1]); got != "" {
				t.Errorf("from page %d offset %d the answer holds %q of a secret:\n%s", p.Number, at, got, raw)
			}
		}
	}
}

// walkDocs are the documents of the walk and size tests: text that filtering
// and JSON escapes make longer, shorter or leave as it is.
func walkDocs() map[string][]knowledge.Page {
	word := "Triển khai dịch vụ trên máy chủ, đợi một phút. "
	r := rand.New(rand.NewSource(20261215)) //nolint:gosec // G404: a fixed seed, not a secret
	random := make([]byte, 37500)
	_, _ = r.Read(random)
	return map[string][]knowledge.Page{
		"prose": {
			{Number: 1, Text: filler(30000), Headings: headingsAt(0, 5000, 12000, 29000)},
			{Number: 2, Text: filler(9000)},
			{Number: 5, Text: filler(26000)},
		},
		"short secrets":          onePage(strings.Repeat(";Pwd=x", 10000)),
		"base64 run":             onePage(base64.StdEncoding.EncodeToString(random)),
		"quotes":                 onePage(strings.Repeat(`"`, 30000)),
		"form feeds":             onePage(strings.Repeat("\u000c", 30000)),
		"controls":               onePage(strings.Repeat("\u0001", 30000)),
		"vietnamese":             {{Number: 1, Text: strings.Repeat(word, 600)}, {Number: 2, Text: strings.Repeat(word, 10)}},
		"many quote pages":       quotePages(12),
		"secret past the margin": farSecret(),
		"key on an edge": {
			{Number: 1, Text: filler(23990) + " password:"}, {Number: 2, Text: "hunter2" + filler(5000)},
		},
	}
}

// hiddenTitle is the title of the heading inside the secret of farSecret.
const hiddenTitle = "hidden heading"

// farSecret returns a page of about 210 KB with a secret past 150,000 bytes,
// more than two margins from the start, so the windows of its later parts do
// not start at the start of the text. A heading lies in the secret.
func farSecret() []knowledge.Page {
	text := filler(160000) + "\npassword=\"" + madeUpPassword + "\n# " + hiddenTitle + "\nx\"\n# after\n"
	hidden, after := strings.Index(text, "# "+hiddenTitle), strings.Index(text, "# after")
	return onePage(text+filler(50000),
		knowledge.Heading{Offset: hidden, Level: 1, Title: hiddenTitle},
		knowledge.Heading{Offset: after, Level: 1, Title: "after"})
}

// quotePages returns n pages of 2,500 quotes, so the size cut falls near and
// on page ends.
func quotePages(n int) []knowledge.Page {
	ps := make([]knowledge.Page, 0, n)
	for i := range n {
		ps = append(ps, knowledge.Page{Number: i + 1, Text: strings.Repeat(`"`, 2499)})
	}
	return ps
}

func TestFilteredGetDocWalk(t *testing.T) {
	for name, pages := range walkDocs() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, pages...)
			text := joinPages(pages)
			// A part is a slice of the whole text filtered once: either the
			// window of every part is the whole text, or, in "secret past
			// the margin", the only match is far shorter than a margin.
			whole, err := secretfilter.Filter(text, toolOutput)
			if err != nil {
				t.Fatal(err)
			}
			// step checks the part from at and returns where the next one
			// starts, or len(text) at the end.
			step := func(at int) int {
				from := cursorAt(pages, at)
				part := decode[partJSON](t, filteredDoc(t, f, 1, &from))
				next, end := len(text), len(text)
				if c := part.next(); c != nil {
					abs, ok := absolute(pages, *c)
					if !ok || abs <= at {
						t.Fatalf("from %+v next = %+v, want a later position of the text", from, *c)
					}
					next, end = abs, abs
					if c.Offset == 0 {
						end-- // the line break before the page is not shown
					}
				}
				want, err := whole.Slice(at, end)
				if err != nil {
					t.Fatalf("from %+v the part ends inside a character: %v", from, err)
				}
				if part.Text != want {
					t.Fatalf("from %+v to %d the text is not that slice of the filtered text", from, end)
				}
				if got := leaks(part.Text, madeUpPassword); got != "" {
					t.Fatalf("from %+v the text holds %q of the secret", from, got)
				}
				if slices.Contains(part.Sections, hiddenTitle) {
					t.Fatalf("from %+v the heading inside the secret is listed", from)
				}
				if last := cursorAt(pages, end-1).Page; part.FirstPage != from.Page || part.LastPage != last {
					t.Fatalf("from %+v pages = %d to %d, want %d to %d", from, part.FirstPage, part.LastPage, from.Page, last)
				}
				return next
			}
			for at := 0; at < len(text); {
				at = step(at)
			}
			step(1)                                 // of "many quote pages", what fits ends just after a page
			r := rand.New(rand.NewSource(20261216)) //nolint:gosec // G404: a fixed seed, not a secret
			for range 25 {
				at := r.Intn(len(text))
				for !startsRune(text, at) {
					at--
				}
				// A line break between pages is not a start of its own.
				if c := cursorAt(pages, at); c.Offset < len(pageText(pages, c.Page)) {
					step(at)
				}
			}
		})
	}
}

// cursorAt returns the position of byte at of joinPages(pages). The line
// break after a page is at the page's end.
func cursorAt(pages []knowledge.Page, at int) knowledge.TextCursor {
	for _, p := range pages {
		if at <= len(p.Text) {
			return knowledge.TextCursor{Page: p.Number, Offset: at}
		}
		at -= len(p.Text) + 1
	}
	return knowledge.TextCursor{}
}

// pageText returns the text of page number.
func pageText(pages []knowledge.Page, number int) string {
	i := slices.IndexFunc(pages, func(p knowledge.Page) bool { return p.Number == number })
	return pages[i].Text
}

func TestFilteredGetDocSize(t *testing.T) {
	docs := walkDocs()
	// Every bound at once: a name, titles and a text that all grow.
	var hs []knowledge.Heading
	for i := range 200 {
		hs = append(hs, knowledge.Heading{Offset: 10 * i, Level: 2, Title: strings.Repeat(";Pwd=x", 30)})
	}
	docs["everything grows"] = onePage(strings.Repeat(";Pwd=x", 10000), hs...)
	for name, pages := range docs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, pages...)
			f.docs[1][0].Name = strings.Repeat(`";Pwd=x`, 36)
			for from := cursor(1, 0); from != nil; {
				raw := filteredDoc(t, f, 1, from)
				if n := utf8.RuneCount(raw); n > 30000 {
					t.Errorf("from %+v the answer has %d characters, want at most 30000", *from, n)
				}
				if n := utf8.RuneCount(secondPass(t, raw)); n > docstools.ResultMaxChars {
					t.Errorf("from %+v the filtered answer has %d characters, want at most %d", *from, n, docstools.ResultMaxChars)
				}
				from = decode[partJSON](t, raw).next()
			}
		})
	}

	t.Run("largest text that fits", func(t *testing.T) {
		f := newFake()
		f.add(1, knowledge.TypeMarkdown, onePage(strings.Repeat(`"`, 30000))...)
		part := decode[partJSON](t, filteredDoc(t, f, 1, nil))
		// 12,499 escaped quotes and the string's own take 25,000 characters.
		if want := cursor(1, 12499); !equalCursor(part.next(), want) || len(part.Text) != want.Offset {
			t.Errorf("next = %+v after %d bytes, want %+v", part.Next, len(part.Text), *want)
		}
	})

	t.Run("start inside a key name", func(t *testing.T) {
		f := newFake()
		f.add(1, knowledge.TypeMarkdown, onePage("xpassword=hunter2"+strings.Repeat(`"`, 30000))...)
		raw := filteredDoc(t, f, 1, cursor(1, 1))
		after := secondPass(t, raw)
		if n := utf8.RuneCount(after); n > docstools.ResultMaxChars {
			t.Errorf("the filtered answer has %d characters, want at most %d", n, docstools.ResultMaxChars)
		}
		if strings.Contains(string(after), "hunter2") {
			t.Errorf("the filtered answer holds the value: %s", head(string(after)))
		}
	})
}

func TestFilteredPositionsSurviveSecondPass(t *testing.T) {
	for _, ending := range []string{
		"password:", `token="`, "Cookie:", "Authorization: Bearer", "-----BEGIN PRIVATE KEY-----",
	} {
		t.Run(ending, func(t *testing.T) {
			f := newFake()
			// The first part ends with the ending, so the JSON after the
			// text's last byte follows it.
			f.add(7, knowledge.TypeMarkdown,
				knowledge.Page{Number: 2, Text: filler(docstools.PartMax-len(ending)) + ending,
					Headings: []knowledge.Heading{{Offset: 0, Level: 1, Title: "Use " + ending}}},
				knowledge.Page{Number: 3, Text: filler(5000)})
			f.docs[7][0].Name = "guide " + ending

			raw := filteredDoc(t, f, 7, nil)
			before, after := decode[partJSON](t, raw), decode[partJSON](t, secondPass(t, raw))
			want := cursor(3, 0)
			if !equalCursor(before.next(), want) || !equalCursor(after.next(), want) {
				t.Errorf("next = %+v, then %+v, want %+v", before.Next, after.Next, *want)
			}
			if after.Doc != 7 || after.FirstPage != 2 || after.LastPage != 2 || len(after.Sections) != 1 {
				t.Errorf("doc %d, pages %d to %d, sections %q; want doc 7, page 2 and one section",
					after.Doc, after.FirstPage, after.LastPage, after.Sections)
			}

			text := "Some words before " + ending
			f.pages[7] = onePage(text)
			hit := knowledge.Hit{DocumentID: 7, Name: "guide " + ending, Page: 1, Section: "Use " + ending, End: len(text)}
			f.hits = []knowledge.Hit{hit, hit}
			hits := decode[hitsJSON](t, secondPass(t, filteredSearch(t, f))).Hits
			if len(hits) != 2 {
				t.Fatalf("got %d hits, want 2", len(hits))
			}
			for _, h := range hits {
				if h.Doc != 7 || h.Page != 1 || h.Offset != 0 || !strings.HasPrefix(h.Snippet, "Some words before") {
					t.Errorf("hit = %+v, want doc 7, page 1, offset 0 and its text", h)
				}
			}
		})
	}
}

func TestFilteredGetDocSections(t *testing.T) {
	const ascii = "Deploy the web guide"
	cjk := strings.Repeat("部", 200) + "\u3000" + strings.Repeat("署", 132)
	if len(cjk) != 999 {
		t.Fatalf("the CJK title has %d bytes, want 999", len(cjk))
	}
	const masked = "intro\npassword=\"line1\n# heading\nline3\"\n# after\nend"
	tests := []struct {
		name     string
		text     string
		headings []knowledge.Heading
		want     []string
	}{
		{"heading inside a secret", masked, []knowledge.Heading{
			{Offset: strings.Index(masked, "# heading"), Level: 1, Title: "heading"},
			{Offset: strings.Index(masked, "# after"), Level: 1, Title: "after"},
		}, []string{"after"}},
		{"title cut at storage", "a\nb", []knowledge.Heading{
			{Offset: 0, Level: 1, Title: ascii + " " + strings.Repeat("x", 1000-len(ascii)-1)},
		}, []string{ascii}},
		{"CJK title cut at storage", "a\nb", []knowledge.Heading{{Offset: 0, Level: 1, Title: cjk}},
			[]string{strings.Repeat("部", 200)}},
		{"title below the storage limit", "a\nb", []knowledge.Heading{
			{Offset: 0, Level: 1, Title: ascii + " " + strings.Repeat("x", 996-len(ascii)-1)},
		}, []string{ascii + " " + strings.Repeat("x", 996-len(ascii)-1)}},
		{"title left empty", "a\nb", []knowledge.Heading{
			{Offset: 0, Level: 1, Title: strings.Repeat("x", 1000)}, {Offset: 2, Level: 1, Title: "\u200b"},
		}, []string{}},
		{"secret in a title", "a\nb", []knowledge.Heading{{Offset: 0, Level: 1, Title: "Use password=" + madeUpPassword}},
			[]string{"Use password=[REDACTED:secret]"}},
		{"secret split by characters that are left out", "a\nb", []knowledge.Heading{
			{Offset: 0, Level: 1, Title: "Use pass\u200bword=" + madeUpPassword},
		}, []string{"Use password=[REDACTED:secret]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, onePage(tt.text, tt.headings...)...)
			part := decode[partJSON](t, filteredDoc(t, f, 1, nil))
			if part.Sections == nil || !slices.Equal(part.Sections, tt.want) || part.MoreSections != 0 {
				t.Errorf("sections = %q and %d more, want %q", part.Sections, part.MoreSections, tt.want)
			}

			// The same titles on a hit.
			f.hits = []knowledge.Hit{{DocumentID: 1, Page: 1, End: 1, Section: tt.headings[0].Title}}
			hit := decode[hitsJSON](t, filteredSearch(t, f)).Hits[0]
			switch {
			case tt.name == "heading inside a secret": // a hit's title has no position
			case len(tt.want) == 0:
				if hit.Section != nil {
					t.Errorf("hit section = %q, want none", *hit.Section)
				}
			case hit.Section == nil || !strings.HasPrefix(tt.want[0], strings.TrimSuffix(*hit.Section, "…")):
				t.Errorf("hit section = %v, want the start of %q", hit.Section, tt.want[0])
			}
		})
	}

	t.Run("long list", func(t *testing.T) {
		var hs []knowledge.Heading
		for i := range 500 {
			hs = append(hs, knowledge.Heading{Offset: 4 * i, Level: 2, Title: fmt.Sprintf(`Part "%03d"`, i)})
		}
		f := newFake()
		f.add(1, knowledge.TypeMarkdown, onePage(filler(3000), hs...)...)
		part := decode[partJSON](t, filteredDoc(t, f, 1, nil))
		n := len(part.Sections)
		if n == 0 || part.MoreSections == 0 || n+part.MoreSections != len(hs) {
			t.Fatalf("%d sections and %d more, want some of each, %d in all", n, part.MoreSections, len(hs))
		}
		// Part \"000\" takes 12 characters, its quotes and comma 3.
		if want := (4000 - 2 + 1) / 15; n != want {
			t.Errorf("%d sections are listed, want the %d that fit", n, want)
		}
		if part.Sections[n-1] != hs[n-1].Title {
			t.Errorf("last section = %q, want %q", part.Sections[n-1], hs[n-1].Title)
		}
	})

	t.Run("only headings of the text shown", func(t *testing.T) {
		f := newFake()
		f.add(1, knowledge.TypeMarkdown, onePage(strings.Repeat(`"`, 20000), headingsAt(0, 3000, 19000)...)...)
		part := decode[partJSON](t, filteredDoc(t, f, 1, nil))
		if want := []string{"H0", "H3000"}; !slices.Equal(part.Sections, want) {
			t.Errorf("sections = %q, want %q", part.Sections, want)
		}
	})
}

// TestFilteredOpenSection pins a known limit: the section open at a part's
// start has no position, so its title is filtered alone, and a heading that
// is inside a secret is named by a part that starts after it.
func TestFilteredOpenSection(t *testing.T) {
	const text = "password=\"line1\n# heading\nline3\" end"
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage(text,
		knowledge.Heading{Offset: strings.Index(text, "# heading"), Level: 1, Title: "heading"})...)

	part := decode[partJSON](t, filteredDoc(t, f, 1, cursor(1, strings.Index(text, "line3"))))
	if want := []string{"heading"}; !slices.Equal(part.Sections, want) {
		t.Errorf("sections = %q, want %q", part.Sections, want)
	}
	if want := "[REDACTED:secret]"; !strings.HasPrefix(part.Text, want) || strings.Contains(part.Text, "line3") {
		t.Errorf("text = %q, want it to start with %q", part.Text, want)
	}

	f.pages[1][0].Headings[0].Title = "password=" + madeUpPassword
	part = decode[partJSON](t, filteredDoc(t, f, 1, cursor(1, len(text)-3)))
	if want := []string{"password=[REDACTED:secret]"}; !slices.Equal(part.Sections, want) {
		t.Errorf("sections = %q, want %q", part.Sections, want)
	}
}

func TestFilteredGetDocChanged(t *testing.T) {
	const processing = "Document 1 is still being processed"
	tests := []struct {
		name   string
		change func(*fakeDocs)
	}{
		{"other text", func(f *fakeDocs) {
			f.around = func(w knowledge.TextWindow) knowledge.TextWindow {
				w.Text = strings.Replace(w.Text, "b", "X", 1)
				return w
			}
		}},
		{"gone", func(f *fakeDocs) { f.errAround = knowledge.ErrNotFound }},
		{"shorter", func(f *fakeDocs) { f.errAround = fmt.Errorf("store: %w", knowledge.ErrBadRequest) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, onePage("a b c")...)
			tt.change(f)
			raw, err := docstools.NewFiltered(f).GetDoc(context.Background(), docstools.GetDocInput{Doc: 1})
			var ue *docstools.UserError
			if !errors.As(err, &ue) || ue.Text != processing || raw != nil {
				t.Errorf("GetDoc = %s, %v; want no answer and %q", raw, err, processing)
			}
		})
	}

	t.Run("store fault", func(t *testing.T) {
		f := newFake()
		f.add(1, knowledge.TypeMarkdown, onePage("a b c")...)
		f.errAround = errStore
		raw, err := docstools.NewFiltered(f).GetDoc(context.Background(), docstools.GetDocInput{Doc: 1})
		var ue *docstools.UserError
		if !errors.Is(err, errStore) || errors.As(err, &ue) || raw != nil {
			t.Errorf("GetDoc = %s, %v; want no answer and the store's fault", raw, err)
		}
	})
}

func TestFilteredGetDocErrorsAsTools(t *testing.T) {
	setup := func() *fakeDocs {
		f := newFake()
		for id, state := range map[int64]knowledge.State{
			1: knowledge.StateIndexed, 2: knowledge.StateExtracting, 3: knowledge.StateExtracted,
			4: knowledge.StateNoText, 5: knowledge.StateFailed, 6: knowledge.StateIndexed,
			8: knowledge.StateIndexed, 9: "unheard of",
		} {
			f.add(id, knowledge.TypeMarkdown, onePage("text")...)
			f.docs[id][0].State = state
		}
		f.docs[6][0].DeletedAt = &deletedAt
		f.noText[8] = 2 // replaced between the reads, twice
		return f
	}
	tests := []struct {
		name string
		in   docstools.GetDocInput
	}{
		{"extracting", docstools.GetDocInput{Doc: 2}},
		{"extracted", docstools.GetDocInput{Doc: 3}},
		{"no text", docstools.GetDocInput{Doc: 4}},
		{"failed", docstools.GetDocInput{Doc: 5}},
		{"deleted", docstools.GetDocInput{Doc: 6}},
		{"unknown", docstools.GetDocInput{Doc: 7}},
		{"empty read twice", docstools.GetDocInput{Doc: 8}},
		{"unknown state", docstools.GetDocInput{Doc: 9}},
		{"page 0", docstools.GetDocInput{Doc: 1, Page: ptr(0), Offset: ptr(1)}},
		{"page past the end", docstools.GetDocInput{Doc: 1, Page: ptr(2)}},
		{"negative offset", docstools.GetDocInput{Doc: 1, Page: ptr(1), Offset: ptr(-1)}},
		{"offset without a page", docstools.GetDocInput{Doc: 1, Offset: ptr(1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, want := newTools(setup()).GetDoc(context.Background(), tt.in)
			raw, got := docstools.NewFiltered(setup()).GetDoc(context.Background(), tt.in)
			if want == nil || got == nil || got.Error() != want.Error() || raw != nil {
				t.Fatalf("GetDoc = %s, %v; want no answer and %v", raw, got, want)
			}
			var gotUser, wantUser *docstools.UserError
			if errors.As(got, &gotUser) != errors.As(want, &wantUser) {
				t.Errorf("error is a UserError: %v, want %v", gotUser != nil, wantUser != nil)
			}
		})
	}
}

func TestFilteredGetDocRoundsStart(t *testing.T) {
	const last = "xđ語😀" // 1, 2, 3 and 4 bytes
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: "first đ"}, knowledge.Page{Number: 2, Text: last})

	for at := range last {
		want := string(filteredDoc(t, f, 1, cursor(2, at)))
		_, size := utf8.DecodeRuneInString(last[at:])
		for k := 1; k < size; k++ {
			if got := string(filteredDoc(t, f, 1, cursor(2, at+k))); got != want {
				t.Errorf("from offset %d the answer is %s, want that of offset %d, %s", at+k, got, at, want)
			}
		}
	}
	for _, m := range f.aroundMax {
		if m != 65536 {
			t.Fatalf("a margin is %d, want 65536", m)
		}
	}

	if got, want := string(filteredDoc(t, f, 1, cursor(2, len(last)))),
		`{"doc":1,"name":"doc-1.md","sections":[],"text":""}`; got != want {
		t.Errorf("at the end of the text the answer is %s, want %s", got, want)
	}

	const position = "That position is not valid for document 1; start again without page and offset"
	for _, from := range []*knowledge.TextCursor{
		cursor(1, len("first đ")+1), cursor(1, len("first đ")+2), cursor(1, len("first đ")+3),
		cursor(2, len(last)+1), cursor(2, len(last)+2), cursor(2, len(last)+3), cursor(2, len(last)+4), cursor(3, 2),
	} {
		raw, err := docstools.NewFiltered(f).GetDoc(context.Background(),
			docstools.GetDocInput{Doc: 1, Page: &from.Page, Offset: &from.Offset})
		var ue *docstools.UserError
		if !errors.As(err, &ue) || ue.Text != position || raw != nil {
			t.Errorf("from %+v GetDoc = %s, %v; want no answer and the position text", *from, raw, err)
		}
	}
}

// TestFilteredGetDocRoundsStartInNoCharacter reads a text that is not valid
// UTF-8, where a continuation byte belongs to no character.
func TestFilteredGetDocRoundsStartInNoCharacter(t *testing.T) {
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage("ab\x80\x80c")...)
	for _, at := range []int{2, 3} {
		_, err := docstools.NewFiltered(f).GetDoc(context.Background(),
			docstools.GetDocInput{Doc: 1, Page: ptr(1), Offset: &at})
		var ue *docstools.UserError
		if !errors.As(err, &ue) || !strings.HasPrefix(ue.Text, "That position is not valid") {
			t.Errorf("from offset %d error = %v, want the position text", at, err)
		}
	}
}

func TestFilteredGetDocJSON(t *testing.T) {
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: strings.Repeat("a", 23999) + "\n",
		Headings: headingsAt(0)}, knowledge.Page{Number: 2, Text: "b"})
	got := string(filteredDoc(t, f, 1, nil))
	want := `{"doc":1,"name":"doc-1.md","first_page":1,"last_page":1,"next":{"page":2,"offset":0},` +
		`"sections":["H0"],"text":"` + strings.Repeat("a", 23999) + `\n"}`
	if got != want {
		t.Errorf("answer = %s, want %s", head(got), head(want))
	}
}

// markedHit returns a hit on text[start:] of the only page of document 1,
// whose snippet marks word.
func markedHit(text string, start int, word string) knowledge.Hit {
	return knowledge.Hit{
		DocumentID: 1, Name: "doc-1.md", Page: 1, Start: start, End: len(text),
		Snippet: []knowledge.Segment{{Text: "…"}, {Text: word, Mark: true}, {Text: " and more"}},
	}
}

func TestFilteredSnippet(t *testing.T) {
	const redacted = "[REDACTED:secret]"
	before, after := strings.Repeat("lorem ipsum ", 100), strings.Repeat(" dolor sit", 100)
	tests := []struct {
		name  string
		text  string
		start int
		word  string
		want  string // the whole excerpt, or its start when it ends with "*"
		holds string
	}{
		{name: "snippet starts at the value", text: "password: hunter2 and more", word: "hunter2",
			want: "password: " + redacted + " and more"},
		{name: "key before the hit's start", text: "password: hunter2 and more", start: len("password: "), word: "more",
			want: redacted + " and more"},
		{name: "chunk past the margin", text: filler(100000) + "\npassword: hunter2 and more", start: 100001, word: "more",
			want: "password: " + redacted + " and more"},
		{name: "full-width key", text: "ｐａｓｓｗｏｒｄ： hunter2 and more", word: "more",
			want: "password: " + redacted + " and more"},
		{name: "located word", text: before + "needle" + after, word: "needle",
			want: "…ipsum lorem ipsum*", holds: " needle dolor"},
		{name: "word near the start", text: "one needle" + after, word: "needle", want: "one needle dolor*"},
		{name: "word inside another is not the place", text: "needlework " + before + "needle" + after, word: "needle",
			want: "…*", holds: " needle dolor"},
		{name: "redacted word", text: before + "password=needle-in-hay" + after, word: "needle", want: "lorem ipsum lorem*"},
		{name: "word redacted after the fold", text: before + "ｐａｓｓｗｏｒｄ：needle" + after, word: "needle",
			want: "lorem ipsum lorem*"},
		{name: "word is also the kind of a marker", text: "password=" + madeUpPassword + " " + before + "secret" + after,
			word: "secret", want: "…ipsum lorem*", holds: " secret dolor"},
		{name: "word is in the kind of a marker", text: "id " + madeUpAWSKey + " " + before + "key" + after,
			word: "key", want: "…ipsum lorem*", holds: " key dolor"},
		{name: "excerpt starts in a secret seen after the fold",
			text: "ｐａｓｓｗｏｒｄ：\"" + strings.Repeat("hunter2 ", 40) + "\" needle" + after, word: "needle",
			want: "…" + redacted + "*", holds: " needle dolor"},
		{name: "redacted, then free", text: "password=needle " + before + "needle" + after, word: "needle",
			want: "…*", holds: " needle dolor"},
		{name: "word not there", text: before + after, word: "needle", want: "lorem ipsum lorem*"},
		{name: "no mark", text: "a\n\n b", want: "a b"},
		{name: "run without spaces before the word", text: strings.Repeat("ab.", 400) + "needle" + after, word: "needle",
			want: "…needle dolor*"},
		// Only the filter after the fold sees these, so they grow then.
		{name: "text before the word grows", text: before + strings.Repeat("；Ｐｗｄ＝ｘ ", 100) + "needle" + after,
			word: "needle", want: "…needle dolor*"},
		{name: "CJK word", text: strings.Repeat("部署 ", 100) + "密" + after, word: "密", want: "…*", holds: " 密 dolor"},
		{name: "secret split by characters that are left out",
			text: "say pass\u200bword=" + madeUpPassword + after, word: "say", want: "say password=" + redacted + " dolor*"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, onePage(tt.text)...)
			f.hits = []knowledge.Hit{markedHit(tt.text, tt.start, tt.word)}
			raw := filteredSearch(t, f)
			hit := decode[hitsJSON](t, raw).Hits[0]
			if hit.Offset != tt.start {
				t.Errorf("offset = %d, want %d", hit.Offset, tt.start)
			}
			if prefix, open := strings.CutSuffix(tt.want, "*"); open {
				if !strings.HasPrefix(hit.Snippet, prefix) || !strings.HasSuffix(hit.Snippet, "…") {
					t.Errorf("snippet = %q, want %q to …", hit.Snippet, prefix)
				}
			} else if hit.Snippet != tt.want {
				t.Errorf("snippet = %q, want %q", hit.Snippet, tt.want)
			}
			if !strings.Contains(hit.Snippet, tt.holds) {
				t.Errorf("snippet = %q, want it to hold %q", hit.Snippet, tt.holds)
			}
			if n := utf8.RuneCountInString(hit.Snippet); n > docstools.HitSnippetMax {
				t.Errorf("snippet has %d characters, want at most %d", n, docstools.HitSnippetMax)
			}
			for _, s := range []string{"hunter2", "-in-hay"} {
				if strings.Contains(string(raw), s) {
					t.Errorf("the answer holds %q: %s", s, raw)
				}
			}
			if got := secondPass(t, raw); string(got) != string(raw) {
				t.Errorf("a second pass changes the answer to %s, from %s", got, raw)
			}
		})
	}
}

// TestFilteredSnippetNoSecretAtAnyWord moves the place of the excerpt and
// the chunk's edges over a text full of secrets.
func TestFilteredSnippetNoSecretAtAnyWord(t *testing.T) {
	text := strings.Repeat("lorem ipsum ", 20) + "password=" + madeUpPassword + " then " + madeUpAWSKey +
		strings.Repeat(" dolor sit", 20) + " session " + madeUpJWT + strings.Repeat(" amet", 130)
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage(text)...)
	for start := range text {
		for _, word := range []string{"lorem", "then", "session", "amet", "hunter2"} {
			f.hits = []knowledge.Hit{markedHit(text, start, word)}
			raw := string(filteredSearch(t, f))
			if got := leaks(raw, madeUpPassword, madeUpAWSKey, madeUpJWT); got != "" {
				t.Fatalf("a chunk from %d with %q marked shows %q of a secret:\n%s", start, word, got, raw)
			}
		}
	}
}

func TestFilteredSearchJSON(t *testing.T) {
	f := newFake()
	if got, want := string(filteredSearch(t, f)), `{"hits":[]}`; got != want {
		t.Errorf("without hits the answer is %s, want %s", got, want)
	}
	const text = "say \"needle\""
	f.add(1, knowledge.TypeMarkdown, onePage(text)...)
	f.hits = []knowledge.Hit{markedHit(text, 0, "needle"), markedHit(text, 4, "needle")}
	f.hits[0].Section = "Tools"
	want := `{"hits":[{"doc":1,"page":1,"offset":0,"name":"doc-1.md","section":"Tools","snippet":"say \"needle\""},` +
		`{"doc":1,"page":1,"offset":4,"name":"doc-1.md","snippet":"\"needle\""}]}`
	if got := string(filteredSearch(t, f)); got != want {
		t.Errorf("answer = %s, want %s", got, want)
	}
}

func TestFilteredSearchSize(t *testing.T) {
	for _, unit := range []string{`"`, ";Pwd=x", `";Pwd=x `, "é"} {
		t.Run(unit, func(t *testing.T) {
			text := strings.Repeat(unit, 4000/len(unit))
			name := strings.Repeat(unit, 255/len(unit))
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, onePage(text)...)
			for range docstools.LimitMax {
				h := markedHit(text, 0, "x")
				h.Name, h.Section = name, name
				f.hits = append(f.hits, h)
			}
			raw := filteredSearch(t, f)
			if n := utf8.RuneCount(raw); n > 30000 {
				t.Errorf("the answer has %d characters, want at most 30000", n)
			}
			after := secondPass(t, raw)
			if n := utf8.RuneCount(after); n > docstools.ResultMaxChars {
				t.Errorf("the filtered answer has %d characters, want at most %d", n, docstools.ResultMaxChars)
			}
			hits := decode[hitsJSON](t, after).Hits
			if len(hits) != docstools.LimitMax {
				t.Fatalf("got %d hits, want %d", len(hits), docstools.LimitMax)
			}
			for _, h := range hits {
				if h.Name == "" || h.Section == nil || h.Snippet == "" {
					t.Errorf("hit = %+v, want a name, a section and a snippet", h)
				}
			}
		})
	}
}

func TestFilteredSearchDropsChangedHit(t *testing.T) {
	const text = "one needle two"
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage(text)...)
	gone, shorter := markedHit(text, 0, "needle"), markedHit(text, 0, "needle")
	gone.DocumentID = 2          // ErrNotFound
	shorter.End = len(text) + 10 // ErrBadRequest
	f.hits = []knowledge.Hit{gone, markedHit(text, 4, "needle"), shorter}

	hits := decode[hitsJSON](t, filteredSearch(t, f)).Hits
	if len(hits) != 1 || hits[0].Doc != 1 || hits[0].Offset != 4 {
		t.Errorf("hits = %+v, want only the one at offset 4", hits)
	}

	f.errAround = errStore
	raw, err := docstools.NewFiltered(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "needle"})
	if !errors.Is(err, errStore) || raw != nil {
		t.Errorf("SearchDocs = %s, %v; want no answer and the store's fault", raw, err)
	}
}

func TestFilteredSearchErrors(t *testing.T) {
	for _, in := range []docstools.SearchInput{
		{}, {Query: " \n\t"}, {Query: "a", Limit: ptr(0)}, {Query: "a", Limit: ptr(-1)}, {Query: "a", Limit: ptr(21)},
	} {
		_, want := newTools(newFake()).SearchDocs(context.Background(), in)
		raw, got := docstools.NewFiltered(newFake()).SearchDocs(context.Background(), in)
		var gotUser, wantUser *docstools.UserError
		if !errors.As(want, &wantUser) || !errors.As(got, &gotUser) || *gotUser != *wantUser || raw != nil {
			t.Errorf("SearchDocs(%+v) = %s, %v; want no answer and %v", in, raw, got, want)
		}
	}

	f := newFake()
	f.errFind = errStore
	raw, err := docstools.NewFiltered(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "a"})
	if !errors.Is(err, errStore) || raw != nil {
		t.Errorf("SearchDocs = %s, %v; want no answer and the store's fault", raw, err)
	}
}

func TestFilteredSearchLimit(t *testing.T) {
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage("needle")...)
	for range docstools.LimitMax {
		f.hits = append(f.hits, markedHit("needle", 0, "needle"))
	}
	for _, tt := range []struct {
		limit *int
		want  int
	}{{nil, docstools.LimitDefault}, {ptr(3), 3}} {
		raw, err := docstools.NewFiltered(f).SearchDocs(context.Background(),
			docstools.SearchInput{Query: " as typed ", Limit: tt.limit})
		if err != nil {
			t.Fatalf("SearchDocs error = %v", err)
		}
		if n := len(decode[hitsJSON](t, raw).Hits); n != tt.want {
			t.Errorf("got %d hits, want %d", n, tt.want)
		}
	}
	if want := []string{" as typed ", " as typed "}; !slices.Equal(f.searchQ, want) {
		t.Errorf("queries = %q, want %q", f.searchQ, want)
	}
}

func TestFilteredSearchStopsWhenCancelled(t *testing.T) {
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage("needle")...)
	f.hits = []knowledge.Hit{markedHit("needle", 0, "needle"), markedHit("needle", 0, "needle")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.around = func(w knowledge.TextWindow) knowledge.TextWindow {
		cancel() // while the first hit is read
		return w
	}
	raw, err := docstools.NewFiltered(f).SearchDocs(ctx, docstools.SearchInput{Query: "needle"})
	if !errors.Is(err, context.Canceled) || raw != nil {
		t.Errorf("SearchDocs = %s, %v; want no answer and context.Canceled", raw, err)
	}
	if n := len(f.aroundMax); n != 1 {
		t.Errorf("%d hits were read, want 1", n)
	}
}

func TestFilteredFilterFailure(t *testing.T) {
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, onePage("needle")...)
	f.hits = []knowledge.Hit{markedHit("needle", 0, "needle")}
	f.around = func(w knowledge.TextWindow) knowledge.TextWindow {
		w.Text += strings.Repeat("a", secretfilter.MaxInput)
		return w
	}
	tools := docstools.NewFiltered(f)
	part, errPart := tools.GetDoc(context.Background(), docstools.GetDocInput{Doc: 1})
	hits, errHits := tools.SearchDocs(context.Background(), docstools.SearchInput{Query: "needle"})
	if !errors.Is(errPart, secretfilter.ErrInput) || part != nil {
		t.Errorf("GetDoc = %s, %v; want no answer and secretfilter.ErrInput", part, errPart)
	}
	if !errors.Is(errHits, secretfilter.ErrInput) || hits != nil {
		t.Errorf("SearchDocs = %s, %v; want no answer and secretfilter.ErrInput", hits, errHits)
	}
}
