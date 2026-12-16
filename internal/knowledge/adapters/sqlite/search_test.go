package sqlite

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// textChunk returns chunk seq of page with its text folded as the indexer
// folds it (ADR 0010 §3), in section 0 titled title.
func textChunk(seq, page int, title, text string) knowledge.Chunk {
	start := seq * 10
	return knowledge.Chunk{
		Seq: seq, Page: page, Start: start, End: start + len(text),
		SectionTitle: title, FoldedTitle: knowledge.Fold(title),
		Body: knowledge.FoldChunk(text),
	}
}

// searchDoc stores a live document of hash h named name, with pages and
// chunks, and leaves it in state, StateExtracted or StateIndexed. It returns
// the document's id.
func searchDoc(t *testing.T, db *platformsqlite.DB, r *Documents, h, name string, typ knowledge.Type,
	pages []knowledge.Page, chunks []knowledge.Chunk, state knowledge.State,
) int64 {
	t.Helper()
	d := newDoc(h, docNow)
	d.Name, d.Type = name, typ
	id := mustInsert(t, db, r, d)
	mustSetJob(t, db, r, id, 7)
	var textBytes int64
	for _, p := range pages {
		textBytes += int64(len(p.Text) + len(p.Title))
	}
	if ok, err := markExtracted(t, db, r, id, 7, h, pages, knowledge.StateExtracted, textBytes); err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
	for start := 0; start < len(chunks); start += knowledge.ChunkBatch {
		if err := insertChunks(t, db, r, h, chunks[start:min(start+knowledge.ChunkBatch, len(chunks))]); err != nil {
			t.Fatalf("InsertChunks: %v", err)
		}
	}
	if state == knowledge.StateIndexed {
		if ok, err := markIndexed(t, db, r, id, 7, h, int64(len(chunks))); err != nil || !ok {
			t.Fatalf("MarkIndexed = %v, %v", ok, err)
		}
	}
	return id
}

// indexedDoc stores a live indexed markdown document of hash h named name
// with chunks and one page, and returns its id.
func indexedDoc(t *testing.T, db *platformsqlite.DB, r *Documents, h, name string, chunks ...knowledge.Chunk) int64 {
	t.Helper()
	return searchDoc(t, db, r, h, name, knowledge.TypeMarkdown, []knowledge.Page{{Number: 1, Text: "text"}},
		chunks, knowledge.StateIndexed)
}

// search runs Search for the member input q with limit.
func search(t *testing.T, r *Documents, q string, limit int) []knowledge.Hit {
	t.Helper()
	hits, err := r.Search(t.Context(), knowledge.MatchExpr(knowledge.QueryPhrases(q)), limit)
	if err != nil {
		t.Fatalf("Search(%q): %v", q, err)
	}
	return hits
}

// hitDocs returns the document ids of hits, in order.
func hitDocs(hits []knowledge.Hit) []int64 {
	out := make([]int64, len(hits))
	for i, h := range hits {
		out[i] = h.DocumentID
	}
	return out
}

func TestSearchRanksAndSnippets(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	most := textChunk(1, 1, "Ingress", "gateway gateway timeout")
	most.Page, most.Start, most.End = 3, 120, 143
	a := indexedDoc(t, db, r, hashOf(1), "a.md", most)
	b := indexedDoc(t, db, r, hashOf(2), "b.md",
		textChunk(1, 1, "", "the gateway was slow today and many other words were written here"))
	indexedDoc(t, db, r, hashOf(3), "c.md",
		textChunk(1, 1, "", "database backup runs nightly"),
		textChunk(2, 1, "", "the scheduler queues jobs"),
		textChunk(3, 1, "", "alerts go to the chat room"),
		textChunk(4, 1, "", "retention removes old rows"))

	hits := search(t, r, "Gateway", 20)
	if got := hitDocs(hits); !slices.Equal(got, []int64{a, b}) {
		t.Fatalf("hits = %v, want %v", got, []int64{a, b})
	}
	first := hits[0]
	if first.Name != "a.md" || first.Type != knowledge.TypeMarkdown || first.Page != 3 || first.Section != "Ingress" ||
		first.Start != 120 || first.End != 143 {
		t.Errorf("first hit = %+v", first)
	}
	if hits[1].Section != "" {
		t.Errorf("section of a chunk without one = %q, want empty", hits[1].Section)
	}
	if !(first.Score > hits[1].Score && hits[1].Score > 0) {
		t.Errorf("scores = %v, %v; want positive and the first higher", first.Score, hits[1].Score)
	}
	wantSnippet := []knowledge.Segment{
		{Text: "gateway", Mark: true}, {Text: " "}, {Text: "gateway", Mark: true}, {Text: " timeout"},
	}
	if !slices.Equal(first.Snippet, wantSnippet) {
		t.Errorf("snippet = %+v, want %+v", first.Snippet, wantSnippet)
	}
	if !slices.Contains(hits[1].Snippet, knowledge.Segment{Text: "gateway", Mark: true}) {
		t.Errorf("snippet = %+v, want gateway marked", hits[1].Snippet)
	}

	// The score is exactly the negated bm25().
	var bm25 float64
	err := db.Reader().QueryRowContext(t.Context(), `SELECT bm25(document_chunks_fts) FROM document_chunks_fts
		WHERE document_chunks_fts MATCH '"gateway"' AND rowid = ?`, chunkIDs(t, db, hashOf(1))[0]).Scan(&bm25)
	if err != nil {
		t.Fatal(err)
	}
	if first.Score != -bm25 {
		t.Errorf("score = %v, want -bm25() = %v", first.Score, -bm25)
	}
}

func TestSearchLimit(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	chunks := make([]knowledge.Chunk, 25)
	for i := range chunks {
		chunks[i] = textChunk(i+1, 1, "", fmt.Sprintf("gateway number %d", i))
	}
	indexedDoc(t, db, r, hashOf(1), "a.md", chunks...)
	if hits := search(t, r, "gateway", 20); len(hits) != 20 {
		t.Errorf("Search with limit 20 = %d hits, want 20", len(hits))
	}
	if hits := search(t, r, "gateway", 5); len(hits) != 5 {
		t.Errorf("Search with limit 5 = %d hits, want 5", len(hits))
	}
	// A limit above MaxHits, or below 1, is read as MaxHits (ADR 0010 §4).
	for _, limit := range []int{30, 0, -1} {
		if hits := search(t, r, "gateway", limit); len(hits) != knowledge.MaxHits {
			t.Errorf("Search with limit %d = %d hits, want %d", limit, len(hits), knowledge.MaxHits)
		}
	}
	if hits := search(t, r, "nothing", 20); hits == nil || len(hits) != 0 {
		t.Errorf("Search without a match = %#v, want an empty slice", hits)
	}
}

// TestKangxiTextUnchanged checks #70 AC 3: the stored page keeps the Kangxi
// radical while the chunk holds its unified form (ADR 0010 §3).
func TestKangxiTextUnchanged(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	const text = "⽂ here"
	searchDoc(t, db, r, hashOf(1), "a.pdf", knowledge.TypePDF, []knowledge.Page{{Number: 1, Text: text}},
		[]knowledge.Chunk{textChunk(1, 1, "", text)}, knowledge.StateIndexed)

	parts, next, err := r.ReadText(t.Context(), hashOf(1), knowledge.TextCursor{}, 1024)
	if err != nil || next != nil || len(parts) != 1 || parts[0].Text != text {
		t.Fatalf("ReadText = %+v, %v, %v; want the page unchanged", parts, next, err)
	}
	var body string
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT body FROM document_chunks").Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "文") || strings.Contains(body, "⽂") {
		t.Errorf("chunk body = %q, want 文 and no U+2F42", body)
	}
	if hits := search(t, r, "文", 20); len(hits) != 1 {
		t.Errorf("Search 文 = %d hits, want 1", len(hits))
	}
}

func TestSearchVietnameseDiacritics(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := indexedDoc(t, db, r, hashOf(1), "a.md", textChunk(1, 1, "", "một đường"))
	for _, q := range []string{"mot", "một", "duong", "đường", "Một Đường", "MOT DUONG"} {
		if got := hitDocs(search(t, r, q, 20)); !slices.Equal(got, []int64{id}) {
			t.Errorf("Search(%q) = %v, want %v", q, got, []int64{id})
		}
	}
}

func TestSearchKangxi(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	radical := indexedDoc(t, db, r, hashOf(1), "a.pdf", textChunk(1, 1, "", "⽂字"))
	run := indexedDoc(t, db, r, hashOf(2), "b.md", textChunk(1, 1, "", "中文文档"))
	if got := hitDocs(search(t, r, "文", 20)); !slices.Equal(slices.Sorted(slices.Values(got)), []int64{radical, run}) {
		t.Errorf("Search 文 = %v, want %v and %v", got, radical, run)
	}
	if got := hitDocs(search(t, r, "文档", 20)); !slices.Equal(got, []int64{run}) {
		t.Errorf("Search 文档 = %v, want %v", got, []int64{run})
	}
	if got := hitDocs(search(t, r, "文字", 20)); !slices.Equal(got, []int64{radical}) {
		t.Errorf("Search 文字 = %v, want %v", got, []int64{radical})
	}
}

func TestSearchSmallCaps(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := indexedDoc(t, db, r, hashOf(1), "a.pdf", textChunk(1, 1, "", " limits"))
	for _, q := range []string{"api", "API"} {
		if got := hitDocs(search(t, r, q, 20)); !slices.Equal(got, []int64{id}) {
			t.Errorf("Search(%q) = %v, want %v", q, got, []int64{id})
		}
	}
}

// TestSearchOnlyIndexedLive checks that hits come only from live indexed
// documents, and that the filter applies before the limit (ADR 0010 §4).
func TestSearchOnlyIndexedLive(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	better := make([]knowledge.Chunk, 25)
	for i := range better {
		better[i] = textChunk(i+1, 1, "", "gateway gateway gateway")
	}
	searchDoc(t, db, r, hashOf(1), "extracted.md", knowledge.TypeMarkdown, []knowledge.Page{{Number: 1, Text: "x"}},
		better, knowledge.StateExtracted)
	deleted := indexedDoc(t, db, r, hashOf(2), "deleted.md", textChunk(1, 1, "", "gateway gateway"))
	mustDelete(t, db, r, deleted)
	live := indexedDoc(t, db, r, hashOf(3), "live.md",
		textChunk(1, 1, "", "the gateway of the live document among many more words"))

	if got := hitDocs(search(t, r, "gateway", 20)); !slices.Equal(got, []int64{live}) {
		t.Errorf("hits = %v, want only %v", got, []int64{live})
	}

	// A deleted and a live document may share a hash; its chunks are hits
	// of the live one, once.
	deletedShared := indexedDoc(t, db, r, hashOf(4), "old.md", textChunk(1, 1, "", "router"))
	mustDelete(t, db, r, deletedShared)
	searchDoc(t, db, r, hashOf(4), "new.md", knowledge.TypeMarkdown, []knowledge.Page{{Number: 1, Text: "x"}},
		nil, knowledge.StateIndexed)
	hits := search(t, r, "router", 20)
	if len(hits) != 1 || hits[0].Name != "new.md" {
		t.Errorf("hits on a shared hash = %+v, want one of new.md", hits)
	}
}

// searchHostile are the hostile inputs of the query tests (fold_test.go):
// each is safe through QueryPhrases and MatchExpr.
var searchHostile = []string{
	`a"b`, `NEAR(a b)`, `col:x`, `x*`, `^x`, "＂x＂", "a\x00b", "\"\xff\"", "\"ʹx\"", `"" OR "`,
	`a AND b NOT c`, "\"＂\"", "a\u0002b\u0003c", "", " ", `"`, `*`, `NEAR`, `OR`, `-x`, `+x`, `(`, `)`, `{a b}:x`,
}

func TestSearchHostileInput(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	indexedDoc(t, db, r, hashOf(1), "a.md", textChunk(1, 1, "Col", "a b c x NEAR OR AND NOT gateway"))
	for _, in := range searchHostile {
		match := knowledge.MatchExpr(knowledge.QueryPhrases(in))
		if _, err := r.Search(t.Context(), match, 20); err != nil {
			t.Errorf("Search(%q) from %q: %v", match, in, err)
		}
	}

	// U+19B0 is a letter to Go but not to unicode61, so its phrase holds no
	// token. Alone it finds nothing; beside another phrase it is ignored.
	const tokenless = "ᦰ"
	if got := knowledge.QueryPhrases(tokenless); len(got) != 1 {
		t.Fatalf("QueryPhrases(U+19B0) = %q, want one phrase", got)
	}
	if hits := search(t, r, tokenless, 20); len(hits) != 0 {
		t.Errorf("token-less phrase alone = %d hits, want none", len(hits))
	}
	if hits := search(t, r, tokenless+" gateway", 20); len(hits) != 1 {
		t.Errorf("token-less phrase and gateway = %d hits, want 1", len(hits))
	}

	// No phrase: no hits and no error; an empty match never reaches FTS5,
	// which refuses it.
	hits, err := r.Search(t.Context(), "", 20)
	if err != nil || hits == nil || len(hits) != 0 {
		t.Errorf("Search(\"\") = %#v, %v; want an empty slice", hits, err)
	}
}

func TestSearchTitleColumn(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := searchDoc(t, db, r, hashOf(1), "net.drawio", knowledge.TypeDrawio,
		[]knowledge.Page{{Number: 2, Title: "Network Topology", Text: "router switch"}},
		[]knowledge.Chunk{textChunk(1, 2, "Network Topology", "router switch")}, knowledge.StateIndexed)
	hits := search(t, r, "topology", 20)
	if len(hits) != 1 || hits[0].DocumentID != id || hits[0].Section != "Network Topology" ||
		hits[0].Type != knowledge.TypeDrawio || hits[0].Page != 2 {
		t.Errorf("hits = %+v, want the drawio page", hits)
	}
}

// readText runs ReadText and fails the test on an error.
func readText(t *testing.T, r *Documents, h string, from knowledge.TextCursor, maxBytes int,
) ([]knowledge.TextPart, *knowledge.TextCursor) {
	t.Helper()
	parts, next, err := r.ReadText(t.Context(), h, from, maxBytes)
	if err != nil {
		t.Fatalf("ReadText(%+v, %d): %v", from, maxBytes, err)
	}
	return parts, next
}

// cursorString renders c, or nil.
func cursorString(c *knowledge.TextCursor) string {
	if c == nil {
		return "nil"
	}
	return fmt.Sprintf("%+v", *c)
}

// checkRead compares parts and next with want and wantNext. A part's
// Headings are nil when it holds none.
func checkRead(t *testing.T, what string, parts []knowledge.TextPart, next *knowledge.TextCursor,
	want []knowledge.TextPart, wantNext *knowledge.TextCursor,
) {
	t.Helper()
	if !reflect.DeepEqual(parts, want) || cursorString(next) != cursorString(wantNext) {
		t.Errorf("%s = %+v, next %s; want %+v, next %s", what, parts, cursorString(next), want, cursorString(wantNext))
	}
}

// pagesDoc stores pages of hashOf(1) for a document left extracted.
func pagesDoc(t *testing.T, pages ...knowledge.Page) *Documents {
	t.Helper()
	db, r := openDocs(t)
	searchDoc(t, db, r, hashOf(1), "a.md", knowledge.TypeMarkdown, pages, nil, knowledge.StateExtracted)
	return r
}

func TestReadText(t *testing.T) {
	t.Parallel()
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: "abc"}, knowledge.Page{Number: 2, Title: "Two", Text: "defgh"})

	parts, next := readText(t, r, hashOf(1), knowledge.TextCursor{}, 4)
	checkRead(t, "first part", parts, next,
		[]knowledge.TextPart{{Page: 1, Offset: 0, Text: "abc"}, {Page: 2, Title: "Two", Offset: 0, Text: "d"}},
		&knowledge.TextCursor{Page: 2, Offset: 1})

	parts, next = readText(t, r, hashOf(1), *next, 1024)
	checkRead(t, "rest", parts, next, []knowledge.TextPart{{Page: 2, Title: "Two", Offset: 1, Text: "efgh"}}, nil)

	// An explicit start on page 1 reads the same as the default.
	parts, next = readText(t, r, hashOf(1), knowledge.TextCursor{Page: 1}, 1024)
	checkRead(t, "all", parts, next, []knowledge.TextPart{
		{Page: 1, Offset: 0, Text: "abc"}, {Page: 2, Title: "Two", Offset: 0, Text: "defgh"},
	}, nil)

	// A hash with no pages has no text.
	parts, next = readText(t, r, hashOf(9), knowledge.TextCursor{}, 1024)
	if parts == nil || len(parts) != 0 || next != nil {
		t.Errorf("ReadText of no pages = %#v, %s; want an empty slice and nil", parts, cursorString(next))
	}
}

// TestTextPartsCutAtBudget reads a 3 MiB page of multi-byte runes in parts
// of the 1 MiB cap: each part is valid UTF-8 and within the budget, and the
// parts give back the page.
func TestTextPartsCutAtBudget(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("aé文😀", 3<<20/10+1)
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: text})
	var (
		got   strings.Builder
		from  knowledge.TextCursor
		reads int
	)
	for {
		reads++
		parts, next := readText(t, r, hashOf(1), from, knowledge.MaxTextPart)
		size := 0
		for _, p := range parts {
			size += len(p.Text)
			if !utf8.ValidString(p.Text) {
				t.Fatalf("part at %+v is not valid UTF-8", p.Offset)
			}
			got.WriteString(p.Text)
		}
		if size > knowledge.MaxTextPart || size == 0 {
			t.Fatalf("read %d gave %d bytes, want 1 to %d", reads, size, knowledge.MaxTextPart)
		}
		if next == nil {
			break
		}
		from = *next
	}
	if got.String() != text || reads != 4 {
		t.Errorf("parts gave %d bytes in %d reads, want the page's %d bytes in 4", got.Len(), reads, len(text))
	}

	// A larger budget is capped at MaxTextPart (ADR 0010 §7).
	parts, _ := readText(t, r, hashOf(1), knowledge.TextCursor{}, 8<<20)
	if len(parts) != 1 || len(parts[0].Text) > knowledge.MaxTextPart {
		t.Errorf("ReadText with 8 MiB = %d parts, want one within %d bytes", len(parts), knowledge.MaxTextPart)
	}
}

func TestReadTextBadCursor(t *testing.T) {
	t.Parallel()
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: "aé"}, knowledge.Page{Number: 3, Text: "z"})
	cases := []struct {
		name     string
		from     knowledge.TextCursor
		maxBytes int
	}{
		{"offset inside a rune", knowledge.TextCursor{Page: 1, Offset: 2}, 1024},
		{"offset past the end", knowledge.TextCursor{Page: 1, Offset: 4}, 1024},
		{"negative offset", knowledge.TextCursor{Page: 1, Offset: -1}, 1024},
		{"offset without a page", knowledge.TextCursor{Page: 0, Offset: 5}, 1024},
		{"negative page", knowledge.TextCursor{Page: -1, Offset: 0}, 1024},
		{"page without a row", knowledge.TextCursor{Page: 2, Offset: 0}, 1024},
		{"page past the last", knowledge.TextCursor{Page: 4, Offset: 0}, 1024},
		{"budget of no rune", knowledge.TextCursor{}, utf8.UTFMax - 1},
		{"no budget", knowledge.TextCursor{}, 0},
	}
	for _, tt := range cases {
		parts, next, err := r.ReadText(t.Context(), hashOf(1), tt.from, tt.maxBytes)
		if !errors.Is(err, knowledge.ErrBadRequest) || parts != nil || next != nil {
			t.Errorf("%s: ReadText(%+v, %d) = %v, %s, %v; want ErrBadRequest", tt.name, tt.from, tt.maxBytes,
				parts, cursorString(next), err)
		}
	}
	// A page with no stored row is refused also for a hash with no pages.
	if _, _, err := r.ReadText(t.Context(), hashOf(9), knowledge.TextCursor{Page: 1}, 1024); !errors.Is(err,
		knowledge.ErrBadRequest) {
		t.Errorf("ReadText of page 1 of no pages: %v, want ErrBadRequest", err)
	}
}

// TestReadTextDefaultStart checks that {0, 0} starts at the first stored
// page, and that a budget ending at the end of a page points at the next
// stored one (ADR 0010 §7).
func TestReadTextDefaultStart(t *testing.T) {
	t.Parallel()
	r := pagesDoc(t, knowledge.Page{Number: 2, Text: "abc"}, knowledge.Page{Number: 4, Text: "de"})

	parts, next := readText(t, r, hashOf(1), knowledge.TextCursor{}, 4)
	checkRead(t, "budget past page 2", parts, next,
		[]knowledge.TextPart{{Page: 2, Text: "abc"}, {Page: 4, Text: "d"}}, &knowledge.TextCursor{Page: 4, Offset: 1})

	parts, next = readText(t, r, hashOf(1), knowledge.TextCursor{}, 5)
	checkRead(t, "budget to the end of the last page", parts, next,
		[]knowledge.TextPart{{Page: 2, Text: "abc"}, {Page: 4, Text: "de"}}, nil)

	r = pagesDoc(t, knowledge.Page{Number: 2, Text: "abcd"}, knowledge.Page{Number: 4, Text: "e"})
	parts, next = readText(t, r, hashOf(1), knowledge.TextCursor{}, 4)
	checkRead(t, "budget at the end of page 2", parts, next,
		[]knowledge.TextPart{{Page: 2, Text: "abcd"}}, &knowledge.TextCursor{Page: 4, Offset: 0})

	parts, next = readText(t, r, hashOf(1), *next, 4)
	checkRead(t, "page 4", parts, next, []knowledge.TextPart{{Page: 4, Text: "e"}}, nil)

	r = pagesDoc(t, knowledge.Page{Number: 2, Text: "abcd"})
	parts, next = readText(t, r, hashOf(1), knowledge.TextCursor{}, 4)
	checkRead(t, "budget at the end of the last page", parts, next, []knowledge.TextPart{{Page: 2, Text: "abcd"}}, nil)
}

// TestReadTextOffsetAtEnd checks that an offset equal to the page's length
// is valid and continues with the next stored page (ADR 0010 §7).
func TestReadTextOffsetAtEnd(t *testing.T) {
	t.Parallel()
	r := pagesDoc(t, knowledge.Page{Number: 2, Text: "abc"}, knowledge.Page{Number: 4, Title: "Four", Text: "de"})

	parts, next := readText(t, r, hashOf(1), knowledge.TextCursor{Page: 2, Offset: 3}, 1024)
	checkRead(t, "from the end of page 2", parts, next, []knowledge.TextPart{{Page: 4, Title: "Four", Text: "de"}}, nil)

	parts, next = readText(t, r, hashOf(1), knowledge.TextCursor{Page: 4, Offset: 2}, 1024)
	checkRead(t, "from the end of the last page", parts, next, []knowledge.TextPart{}, nil)
}

// TestReadTextCutAtPageStart checks a budget that ends a few bytes into a
// later page whose first character is longer: the part stops before that
// character, never inside it, and every next cursor reads on.
func TestReadTextCutAtPageStart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		first, second string
		want          []knowledge.TextPart
	}{
		{"2-byte rune", "abc", "\u00e9def", []knowledge.TextPart{{Page: 1, Text: "abc"}}},
		{"3-byte rune", "ab", "\u6587\u6863x", []knowledge.TextPart{{Page: 1, Text: "ab"}}},
		{"4-byte rune", "a", "\U0001F600yz", []knowledge.TextPart{{Page: 1, Text: "a"}}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := pagesDoc(t, knowledge.Page{Number: 1, Text: tt.first}, knowledge.Page{Number: 2, Text: tt.second})
			parts, next := readText(t, r, hashOf(1), knowledge.TextCursor{}, 4)
			checkRead(t, "first read", parts, next, tt.want, &knowledge.TextCursor{Page: 2, Offset: 0})

			// Reading on with the same budget gives back the pages.
			var got strings.Builder
			from := knowledge.TextCursor{}
			for reads := 0; ; reads++ {
				if reads > 10 {
					t.Fatalf("no end after %d reads", reads)
				}
				parts, next := readText(t, r, hashOf(1), from, 4)
				for _, p := range parts {
					if !utf8.ValidString(p.Text) {
						t.Fatalf("part %+v is not valid UTF-8", p)
					}
					got.WriteString(p.Text)
				}
				if next == nil {
					break
				}
				from = *next
			}
			if got.String() != tt.first+tt.second {
				t.Errorf("reads gave %q, want %q", got.String(), tt.first+tt.second)
			}
		})
	}
}

// TestReadTextHeadings checks that each part carries the headings that
// start inside it and the title of the section open at its start (ADR 0014
// decision 6, amending ADR 0010 §7).
func TestReadTextHeadings(t *testing.T) {
	t.Parallel()
	one := knowledge.Heading{Offset: 0, Level: 1, Title: "One"}
	two := knowledge.Heading{Offset: 1000, Level: 2, Title: "Two"}
	three := knowledge.Heading{Offset: 5000, Level: 2, Title: "Three"}
	text := []byte(strings.Repeat("x", 6000))
	copy(text[0:], "# One\n")
	copy(text[1000:], "## Two\n")
	copy(text[5000:], "## Three\n")
	// Page 2 has a heading at its length, which lies in no part (ADR 0010
	// §1); page 3 has one at offset 0; page 4 has none.
	four := knowledge.Heading{Offset: 2, Level: 1, Title: "Four"}
	end := knowledge.Heading{Offset: 4, Level: 1, Title: "End"}
	five := knowledge.Heading{Offset: 0, Level: 1, Title: "Five"}
	r := pagesDoc(t,
		knowledge.Page{Number: 1, Text: string(text), Headings: []knowledge.Heading{one, two, three}},
		knowledge.Page{Number: 2, Title: "P2", Text: "abcd", Headings: []knowledge.Heading{four, end}},
		knowledge.Page{Number: 3, Text: "efg", Headings: []knowledge.Heading{five}},
		knowledge.Page{Number: 4, Text: "hij"},
	)
	// Page 3's part starts at its heading at 0, which is in its headings
	// and its open section; page 4's part has neither.
	page3 := knowledge.TextPart{Page: 3, Offset: 0, Text: "efg", Headings: []knowledge.Heading{five}, OpenSection: "Five"}
	page4 := knowledge.TextPart{Page: 4, Offset: 0, Text: "hij"}
	cases := []struct {
		name     string
		from     knowledge.TextCursor
		maxBytes int
		want     []knowledge.TextPart
		wantNext *knowledge.TextCursor
	}{
		{"start", knowledge.TextCursor{Page: 1}, 3000, []knowledge.TextPart{{
			Page: 1, Offset: 0, Text: string(text[:3000]),
			Headings: []knowledge.Heading{one, two}, OpenSection: "One",
		}}, &knowledge.TextCursor{Page: 1, Offset: 3000}},
		{"inside a section", knowledge.TextCursor{Page: 1, Offset: 2000}, 4000, []knowledge.TextPart{{
			Page: 1, Offset: 2000, Text: string(text[2000:]),
			Headings: []knowledge.Heading{three}, OpenSection: "Two",
		}}, &knowledge.TextCursor{Page: 2}},
		{"at a heading", knowledge.TextCursor{Page: 1, Offset: 1000}, 100, []knowledge.TextPart{{
			Page: 1, Offset: 1000, Text: string(text[1000:1100]),
			Headings: []knowledge.Heading{two}, OpenSection: "Two",
		}}, &knowledge.TextCursor{Page: 1, Offset: 1100}},
		{"heading at the last byte", knowledge.TextCursor{Page: 1}, 1001, []knowledge.TextPart{{
			Page: 1, Offset: 0, Text: string(text[:1001]),
			Headings: []knowledge.Heading{one, two}, OpenSection: "One",
		}}, &knowledge.TextCursor{Page: 1, Offset: 1001}},
		{"ends before a heading", knowledge.TextCursor{Page: 1, Offset: 1}, 999, []knowledge.TextPart{{
			Page: 1, Offset: 1, Text: string(text[1:1000]), OpenSection: "One",
		}}, &knowledge.TextCursor{Page: 1, Offset: 1000}},
		{"across pages", knowledge.TextCursor{Page: 1, Offset: 5999}, 1024, []knowledge.TextPart{
			{Page: 1, Offset: 5999, Text: string(text[5999:]), OpenSection: "Three"},
			{Page: 2, Title: "P2", Offset: 0, Text: "abcd", Headings: []knowledge.Heading{four}},
			page3, page4,
		}, nil},
		{"starts at a page end", knowledge.TextCursor{Page: 1, Offset: 6000}, 1024, []knowledge.TextPart{
			{Page: 2, Title: "P2", Offset: 0, Text: "abcd", Headings: []knowledge.Heading{four}},
			page3, page4,
		}, nil},
		{"after the last heading but the one at the end", knowledge.TextCursor{Page: 2, Offset: 3}, 1024,
			[]knowledge.TextPart{
				{Page: 2, Title: "P2", Offset: 3, Text: "d", OpenSection: "Four"},
				page3, page4,
			}, nil},
	}
	for _, tt := range cases {
		parts, next := readText(t, r, hashOf(1), tt.from, tt.maxBytes)
		checkRead(t, tt.name, parts, next, tt.want, tt.wantNext)
	}
}

// TestReadTextBadHeadings checks that stored headings that do not decode
// fail the read rather than return a part without them.
func TestReadTextBadHeadings(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	searchDoc(t, db, r, hashOf(1), "a.md", knowledge.TypeMarkdown,
		[]knowledge.Page{{Number: 1, Text: "abc"}}, nil, knowledge.StateExtracted)
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE document_pages SET headings = '{"offset":0}' WHERE hash = ?`, hashOf(1))
		return err
	})
	if err != nil {
		t.Fatalf("set headings: %v", err)
	}
	parts, next, err := r.ReadText(t.Context(), hashOf(1), knowledge.TextCursor{}, 1024)
	if err == nil || errors.Is(err, knowledge.ErrBadRequest) || parts != nil || next != nil {
		t.Errorf("ReadText = %v, %s, %v; want an error that is not ErrBadRequest", parts, cursorString(next), err)
	}
}

// windowString renders w.
func windowString(w knowledge.TextWindow) string {
	return fmt.Sprintf("%q [%d:%d]", w.Text, w.Start, w.End)
}

// wantWindow computes in Go what ReadAround must return for valid
// positions: the pages joined by "\n", cut margin bytes around the range,
// with the two ends moved inwards to a character start.
func wantWindow(pages []knowledge.Page, from, to knowledge.TextCursor, margin int) knowledge.TextWindow {
	var all strings.Builder
	start, end := 0, 0
	for i, p := range pages {
		if i > 0 {
			all.WriteByte('\n')
		}
		if p.Number == from.Page {
			start = all.Len() + from.Offset
		}
		if p.Number == to.Page {
			end = all.Len() + to.Offset
		}
		all.WriteString(p.Text)
	}
	text := all.String()
	lo, hi := max(start-margin, 0), min(end+margin, len(text))
	for lo < start && !utf8.RuneStart(text[lo]) {
		lo++
	}
	for hi > end && hi < len(text) && !utf8.RuneStart(text[hi]) {
		hi--
	}
	return knowledge.TextWindow{Text: text[lo:hi], Start: start - lo, End: end - lo}
}

func TestReadAround(t *testing.T) {
	t.Parallel()
	// Joined: "abcde\nfgh\nijklm".
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: "abcde"}, knowledge.Page{Number: 3, Title: "Three", Text: "fgh"},
		knowledge.Page{Number: 4, Text: "ijklm"})
	at := func(page, offset int) knowledge.TextCursor { return knowledge.TextCursor{Page: page, Offset: offset} }
	cases := []struct {
		name     string
		from, to knowledge.TextCursor
		margin   int
		want     knowledge.TextWindow
	}{
		{"inside one page", at(1, 2), at(1, 3), 1, knowledge.TextWindow{Text: "bcd", Start: 1, End: 2}},
		{"margins clipped at both ends", at(1, 1), at(4, 4), 100,
			knowledge.TextWindow{Text: "abcde\nfgh\nijklm", Start: 1, End: 14}},
		{"largest margin", at(3, 0), at(3, 3), knowledge.MaxTextPart,
			knowledge.TextWindow{Text: "abcde\nfgh\nijklm", Start: 6, End: 9}},
		{"margins over three pages and a gap", at(3, 1), at(3, 2), 4,
			knowledge.TextWindow{Text: "de\nfgh\nij", Start: 4, End: 5}},
		{"margins of one joint", at(3, 0), at(3, 3), 1, knowledge.TextWindow{Text: "\nfgh\n", Start: 1, End: 4}},
		{"range over two pages", at(1, 3), at(3, 2), 1, knowledge.TextWindow{Text: "cde\nfgh", Start: 1, End: 6}},
		{"range over three pages", at(1, 4), at(4, 1), 0, knowledge.TextWindow{Text: "e\nfgh\ni", Start: 0, End: 7}},
		{"empty range", at(3, 1), at(3, 1), 2, knowledge.TextWindow{Text: "\nfgh", Start: 2, End: 2}},
		{"empty range without a margin", at(3, 1), at(3, 1), 0, knowledge.TextWindow{}},
		{"empty range at the start", at(1, 0), at(1, 0), 2, knowledge.TextWindow{Text: "ab", Start: 0, End: 0}},
		{"empty range at a page's end", at(1, 5), at(1, 5), 2, knowledge.TextWindow{Text: "de\nf", Start: 2, End: 2}},
		{"from a page's end to the next page", at(1, 5), at(3, 0), 0, knowledge.TextWindow{Text: "\n", Start: 0, End: 1}},
		{"to a page's end", at(3, 1), at(3, 3), 1, knowledge.TextWindow{Text: "fgh\n", Start: 1, End: 3}},
		{"empty range at the end of the text", at(4, 5), at(4, 5), 2, knowledge.TextWindow{Text: "lm", Start: 2, End: 2}},
		{"margin 0", at(1, 1), at(1, 4), 0, knowledge.TextWindow{Text: "bcd", Start: 0, End: 3}},
		{"the whole text", at(1, 0), at(4, 5), 0, knowledge.TextWindow{Text: "abcde\nfgh\nijklm", Start: 0, End: 15}},
	}
	for _, tt := range cases {
		got, err := r.ReadAround(t.Context(), hashOf(1), tt.from, tt.to, tt.margin)
		if err != nil || got != tt.want {
			t.Errorf("%s: ReadAround(%+v, %+v, %d) = %s, %v; want %s", tt.name, tt.from, tt.to, tt.margin,
				windowString(got), err, windowString(tt.want))
		}
	}
}

// TestReadAroundUTF8 checks that a margin which ends inside a character
// moves inwards to its boundary.
func TestReadAroundUTF8(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"đường", "漢字"} {
		pages := []knowledge.Page{
			{Number: 1, Text: strings.Repeat(word, 2)},
			{Number: 2, Text: strings.Repeat(word, 3)},
			{Number: 3, Text: strings.Repeat(word, 2)},
		}
		r := pagesDoc(t, pages...)
		from := knowledge.TextCursor{Page: 2, Offset: len(word)}
		to := knowledge.TextCursor{Page: 2, Offset: 2 * len(word)}
		for margin := range 2*len(word) + 9 {
			got, err := r.ReadAround(t.Context(), hashOf(1), from, to, margin)
			if err != nil {
				t.Fatalf("%s, margin %d: %v", word, margin, err)
			}
			if !utf8.ValidString(got.Text) || got.Text[got.Start:got.End] != word {
				t.Errorf("%s, margin %d: %s, want valid UTF-8 around the word", word, margin, windowString(got))
			}
			if want := wantWindow(pages, from, to, margin); got != want {
				t.Errorf("%s, margin %d: %s, want %s", word, margin, windowString(got), windowString(want))
			}
		}
	}
}

func TestReadAroundRefuses(t *testing.T) {
	t.Parallel()
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: "aé"}, knowledge.Page{Number: 3, Text: "z"})
	at := func(page, offset int) knowledge.TextCursor { return knowledge.TextCursor{Page: page, Offset: offset} }
	refused := func(name string, r *Documents, h string, from, to knowledge.TextCursor, margin int) {
		t.Helper()
		got, err := r.ReadAround(t.Context(), h, from, to, margin)
		if !errors.Is(err, knowledge.ErrBadRequest) || got != (knowledge.TextWindow{}) {
			t.Errorf("%s: ReadAround(%+v, %+v, %d) = %d bytes, %v; want ErrBadRequest", name, from, to, margin,
				len(got.Text), err)
		}
	}
	cases := []struct {
		name     string
		from, to knowledge.TextCursor
	}{
		{"from inside a character", at(1, 2), at(1, 3)},
		{"to inside a character", at(1, 0), at(1, 2)},
		{"empty range inside a character", at(1, 2), at(1, 2)},
		{"from past its page's end", at(1, 4), at(3, 0)},
		{"to past its page's end", at(1, 0), at(1, 4)},
		{"to far past its page's end", at(1, 0), at(3, math.MaxInt)},
		{"negative from offset", at(1, -1), at(1, 1)},
		{"negative to offset", at(1, 0), at(3, -1)},
		{"zero cursors", at(0, 0), at(0, 0)},
		{"from page 0", at(0, 0), at(1, 1)},
		{"negative page", at(-1, 0), at(1, 1)},
		{"from page without a row", at(2, 0), at(3, 0)},
		{"to page without a row", at(1, 0), at(2, 0)},
		{"to page past the last", at(1, 0), at(4, 0)},
		{"from after to in a page", at(1, 1), at(1, 0)},
		{"from after to across pages", at(3, 0), at(1, 3)},
	}
	for _, tt := range cases {
		for _, margin := range []int{0, 8} {
			refused(tt.name, r, hashOf(1), tt.from, tt.to, margin)
		}
	}
	refused("negative margin", r, hashOf(1), at(1, 0), at(1, 1), -1)
	refused("margin too large", r, hashOf(1), at(1, 0), at(1, 1), knowledge.MaxTextPart+1)
	refused("no pages", r, hashOf(9), at(1, 0), at(1, 0), 8)

	// A range may hold MaxTextPart bytes, joints included, and no more.
	half := strings.Repeat("x", knowledge.MaxTextPart/2)
	r = pagesDoc(t, knowledge.Page{Number: 1, Text: half}, knowledge.Page{Number: 2, Text: half})
	got, err := r.ReadAround(t.Context(), hashOf(1), at(1, 1), at(2, len(half)), 1)
	if err != nil || got.End-got.Start != knowledge.MaxTextPart || got.Text != half+"\n"+half {
		t.Errorf("range of MaxTextPart = %d bytes [%d:%d], %v", len(got.Text), got.Start, got.End, err)
	}
	refused("range too large", r, hashOf(1), at(1, 0), at(2, len(half)), 0)
}

// TestReadAroundEqualsReadText checks, for random ranges and margins over
// pages of mixed characters, that the range is the text ReadText gives and
// that the window is the one computed in Go.
func TestReadAroundEqualsReadText(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(18, 21)) //nolint:gosec // a fixed seed, so a failure can be repeated
	runes := []rune("ab \nđườ漢字😀")
	var pages []knowledge.Page
	var positions []knowledge.TextCursor // every valid one, in order
	for number := 1; number <= 12; number += 1 + rng.IntN(2) {
		var text strings.Builder
		for range 1 + rng.IntN(12) {
			positions = append(positions, knowledge.TextCursor{Page: number, Offset: text.Len()})
			text.WriteRune(runes[rng.IntN(len(runes))])
		}
		positions = append(positions, knowledge.TextCursor{Page: number, Offset: text.Len()})
		pages = append(pages, knowledge.Page{Number: number, Text: text.String()})
	}
	r := pagesDoc(t, pages...)

	for range 500 {
		i, j := rng.IntN(len(positions)), rng.IntN(len(positions))
		from, to, margin := positions[min(i, j)], positions[max(i, j)], rng.IntN(60)
		got, err := r.ReadAround(t.Context(), hashOf(1), from, to, margin)
		if err != nil {
			t.Fatalf("ReadAround(%+v, %+v, %d): %v", from, to, margin, err)
		}
		parts, _ := readText(t, r, hashOf(1), from, knowledge.MaxTextPart)
		var joined strings.Builder
		page := from.Page
		for _, p := range parts {
			if p.Page > to.Page {
				break
			}
			if p.Page != page {
				joined.WriteByte('\n')
				page = p.Page
			}
			if p.Page == to.Page {
				p.Text = p.Text[:to.Offset-p.Offset]
			}
			joined.WriteString(p.Text)
		}
		if text := got.Text[got.Start:got.End]; text != joined.String() {
			t.Errorf("range %+v to %+v = %q, want ReadText's %q", from, to, text, joined.String())
		}
		if want := wantWindow(pages, from, to, margin); got != want {
			t.Errorf("ReadAround(%+v, %+v, %d) = %s, want %s", from, to, margin, windowString(got), windowString(want))
		}
	}
}

// TestReadAroundAllocatesThePartOnly checks that a page's whole text never
// reaches the Go heap (ADR 0021 decision 10). It is not parallel, since
// TotalAlloc counts the whole process.
func TestReadAroundAllocatesThePartOnly(t *testing.T) {
	const (
		pageSize = 16 << 20
		margin   = 64 << 10
		size     = 4000
		limit    = 2 << 20
	)
	r := pagesDoc(t, knowledge.Page{Number: 1, Text: strings.Repeat("0123456789abcdef", pageSize/16)})
	from := knowledge.TextCursor{Page: 1, Offset: pageSize / 2}
	to := knowledge.TextCursor{Page: 1, Offset: pageSize/2 + size}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := r.ReadAround(t.Context(), hashOf(1), from, to, margin)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("ReadAround: %v", err)
	}
	if len(got.Text) != size+2*margin || got.Start != margin || got.End != margin+size {
		t.Errorf("window = %d bytes [%d:%d], want %d [%d:%d]", len(got.Text), got.Start, got.End,
			size+2*margin, margin, margin+size)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > limit {
		t.Errorf("ReadAround allocated %d bytes, want at most %d", n, limit)
	}
}

// TestReadAroundParallel runs more reads at once than there are reader
// connections (ADR 0005 §2): each holds one at a time, so all finish.
func TestReadAroundParallel(t *testing.T) {
	t.Parallel()
	pages := []knowledge.Page{
		{Number: 1, Text: strings.Repeat("đường ", 20000)},
		{Number: 2, Text: strings.Repeat("漢字", 20000)},
	}
	r := pagesDoc(t, pages...)
	from, to := knowledge.TextCursor{Page: 1, Offset: 9}, knowledge.TextCursor{Page: 2, Offset: 3000}
	want := wantWindow(pages, from, to, 64<<10)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := r.ReadAround(ctx, hashOf(1), from, to, 64<<10)
			if err != nil || got != want {
				t.Errorf("ReadAround = %d bytes [%d:%d], %v; want %d [%d:%d]", len(got.Text), got.Start, got.End, err,
					len(want.Text), want.Start, want.End)
			}
		})
	}
	wg.Wait()
}
