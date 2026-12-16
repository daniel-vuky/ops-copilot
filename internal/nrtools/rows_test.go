package nrtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// rowOf returns a row of exactly n characters whose form the filter keeps.
// Every character of its text takes 2 bytes.
func rowOf(n int) string {
	return `{"m":"` + strings.Repeat("é", n-len(`{"m":""}`)) + `"}`
}

func TestEncodeOrder(t *testing.T) {
	a := answer{
		since: "2026-12-15T00:00:00Z", until: "2026-12-16T00:00:00Z",
		messages: []string{"slow"}, notes: []string{noteLimit},
		rows: rawRows(`{"a": 1}`, rowOf(rowsMax)), offset: 0,
	}
	raw, err := a.encode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"since":"2026-12-15T00:00:00Z","until":"2026-12-16T00:00:00Z","messages":["slow"],"notes":["` +
		noteLimit + `"],"row_count":2,"offset":0,"next_offset":1,"rows":[{"a":1}]}`
	if string(raw) != want {
		t.Errorf("answer = %s\nwant     %s", raw, want)
	}

	raw, err = answer{}.encode(context.Background())
	if want := `{"row_count":0,"offset":0,"rows":[]}`; err != nil || string(raw) != want {
		t.Errorf("empty answer = %s, %v, want %s", raw, err, want)
	}
}

func TestPageBounds(t *testing.T) {
	tests := []struct {
		name   string
		sizes  []int
		offset int
		shown  int
		next   int // 0 for none
	}{
		{"no rows", nil, 0, 0, 0},
		{"exactly full with the comma", []int{14_000, 13_999}, 0, 2, 0},
		{"one character over", []int{14_000, 14_000}, 0, 1, 1},
		{"first row alone over the limit", []int{40_000, 10}, 0, 1, 1},
		{"last row over the limit", []int{10, 40_000}, 1, 1, 0},
		{"long row waits for the next page", []int{10, 40_000, 10}, 0, 1, 1},
		{"offset in the middle", []int{10, 10, 10}, 1, 2, 0},
		{"offset at the end", []int{10, 10}, 2, 0, 0},
		{"offset past the end", []int{10, 10}, 9_000_000, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rows []json.RawMessage
			for _, n := range tt.sizes {
				rows = append(rows, json.RawMessage(rowOf(n)))
			}
			raw, err := answer{rows: rows, offset: tt.offset}.encode(context.Background())
			doc := mustAnswer(t, raw, err)
			if len(doc.Rows) != tt.shown || *doc.RowCount != len(rows) || *doc.Offset != tt.offset {
				t.Errorf("rows = %d, row_count = %d, offset = %d, want %d, %d, %d",
					len(doc.Rows), *doc.RowCount, *doc.Offset, tt.shown, len(rows), tt.offset)
			}
			switch {
			case tt.next == 0 && doc.NextOffset != nil:
				t.Errorf("next_offset = %d, want none", *doc.NextOffset)
			case tt.next != 0 && (doc.NextOffset == nil || *doc.NextOffset != tt.next):
				t.Errorf("next_offset = %v, want %d", doc.NextOffset, tt.next)
			}
		})
	}
}

// TestPaging follows next_offset over rows of mixed size, some of which grow
// when masked, and wants every row once and in order.
func TestPaging(t *testing.T) {
	const n = 400
	var rows []json.RawMessage
	for i := range n {
		row := fmt.Sprintf(`{"n":%d,"message":%q`, i, strings.Repeat("disk é ", i*37%300))
		if i%3 == 0 {
			row += `,"list":[` + strings.Repeat(`{"pin":1},`, i%90) + `{"pin":1}]` // 1 becomes a marker
		}
		rows = append(rows, json.RawMessage(row+"}"))
	}
	rows[200] = json.RawMessage(`{"n":200,"message":"` + strings.Repeat("x ", 20_000) + `"}`)

	var got []int
	pages := 0
	for offset := 0; ; pages++ {
		if pages > n {
			t.Fatal("paging does not end")
		}
		raw, err := answer{rows: rows, offset: offset}.encode(context.Background())
		doc := mustAnswer(t, raw, err)
		size := len(doc.Rows) - 1
		for _, r := range doc.Rows {
			var row struct{ N int }
			if err := json.Unmarshal(r, &row); err != nil {
				t.Fatal(err)
			}
			got = append(got, row.N)
			size += utf8.RuneCount(r)
		}
		if len(doc.Rows) > 1 && (size > 28_000 || utf8.RuneCount(raw) > 30_100) {
			t.Errorf("page at %d: rows of %d characters, answer of %d", offset, size, utf8.RuneCount(raw))
		}
		if doc.NextOffset == nil {
			break
		}
		if *doc.NextOffset != offset+len(doc.Rows) {
			t.Fatalf("page at %d: next_offset = %d after %d rows", offset, *doc.NextOffset, len(doc.Rows))
		}
		offset = *doc.NextOffset
	}
	want := make([]int, n)
	for i := range want {
		want[i] = i
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pages gave rows %v", got)
	}
	if pages < 3 {
		t.Errorf("%d pages, too few to test a boundary", pages)
	}
}

// TestRowsAreAnyJSON checks rows that are not objects or not valid UTF-8.
func TestRowsAreAnyJSON(t *testing.T) {
	rows := rawRows(`null`, ` 12.50 `, `"password=`+testPassword+`"`, `[1, [2]]`, "{\"m\":\"a\xffb\"}", `{}`)
	raw, err := answer{rows: rows}.encode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := `[null,12.50,"password=[REDACTED:secret]",[1,[2]],{"m":"a` + "�" + `b"},{}]}`
	if !strings.HasSuffix(string(raw), `"rows":`+want) {
		t.Errorf("answer = %s, want rows %s", raw, want)
	}
	decodeAnswer(t, raw)
}

// TestRowThatIsNotJSON checks that the filter's failure drops the answer.
func TestRowThatIsNotJSON(t *testing.T) {
	for name, row := range map[string]string{
		"empty": "", "text": "zebra", "truncated": `{"a":"zebra`, "two values": `{"zebra":1} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := answer{rows: rawRows(`{"a":1}`, row)}.encode(context.Background())
			if !errors.Is(err, secretfilter.ErrInput) {
				t.Fatalf("err = %v, want one that wraps ErrInput", err)
			}
			if raw != nil || strings.Contains(err.Error(), "zebra") {
				t.Errorf("answer = %q, err = %v, want no answer and no row in the error", raw, err)
			}
		})
	}
}

func TestEncodeStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, err := answer{rows: rawRows(`{}`)}.encode(ctx)
	if raw != nil || err != context.Canceled { //nolint:errorlint // it must come as it is
		t.Errorf("answer = %q, err = %v, want context.Canceled itself", raw, err)
	}
}

func TestMessages(t *testing.T) {
	long := strings.Repeat("slow ", 400)
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"none", nil, nil},
		{"only empty ones", []string{"", ""}, nil},
		{"each filtered", []string{"password=" + testPassword, "", "key " + testToken}, []string{
			"password=[REDACTED:secret]", "key [REDACTED:newrelic_key]"}},
		{"a long one is cut", []string{"first", long, "last"}, []string{
			"first", long[:1000-utf8.RuneCountInString(`["first","","…"]`)], "…"}},
		{"no marker is split", []string{strings.Repeat("a ", 490) + testToken}, []string{
			strings.Repeat("a ", 490), "…"}},
		{"nothing left of the last one", []string{strings.Repeat("a", 970), testToken}, []string{
			strings.Repeat("a", 970), "…"}},
		{"escapes are counted", []string{strings.Repeat("\x01", 500)}, []string{strings.Repeat("\x01", 165), "…"}},
		{"invalid UTF-8", []string{"a\xffb"}, []string{"a�b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := answer{messages: tt.in}.encode(context.Background())
			doc := mustAnswer(t, raw, err)
			if !slices.Equal(doc.Messages, tt.want) {
				t.Errorf("messages = %q\nwant       %q", doc.Messages, tt.want)
			}
			if tt.want == nil && strings.Contains(string(raw), "messages") {
				t.Errorf("answer = %s, want no messages member", raw)
			}
		})
	}
}

// messagesList returns the list of messages as it stands in the answer raw.
func messagesList(t *testing.T, raw []byte) string {
	t.Helper()
	var doc struct{ Messages json.RawMessage }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return string(doc.Messages)
}

// TestMessagesListBound checks the list's JSON form near its limit, whatever
// is left for the last message, and that it always says when it is not whole.
func TestMessagesListBound(t *testing.T) {
	for n := 950; n <= 1010; n++ {
		in := []string{strings.Repeat("é", n), "zebras é", "tail"}
		raw, err := answer{messages: in}.encode(context.Background())
		doc := mustAnswer(t, raw, err)
		list := messagesList(t, raw)
		if got := utf8.RuneCountInString(list); got > 1000 || got < 900 {
			t.Errorf("a first message of %d characters gives a list of %d: %.40s", n, got, list)
		}
		if !slices.Equal(doc.Messages, in) && doc.Messages[len(doc.Messages)-1] != "…" {
			t.Errorf("a first message of %d characters: the list does not say that it was cut", n)
		}
		if slices.Contains(doc.Messages, "") {
			t.Errorf("a first message of %d characters leaves an empty one", n)
		}
	}
}

// cutSecrets are texts whose secret stands right after its name, so that a cut
// before the marker leaves the name at the end, or left of it when the filter
// would take the rest for the secret.
var cutSecrets = []struct{ name, secret, left string }{
	{"password=", testPassword, "password="},
	{"password: ", testPassword, "password: "},
	{"Authorization: Bearer ", testRandom, "Authorization: "},
}

// TestCutMessageIsStable checks that a second pass finds nothing more to mask
// in a message cut right after the name of a secret.
func TestCutMessageIsStable(t *testing.T) {
	for _, tt := range cutSecrets {
		t.Run(tt.name, func(t *testing.T) {
			fill := strings.Repeat("a ", (985-len(tt.name))/2)
			raw, err := answer{messages: []string{fill + tt.name + tt.secret + " tail"}}.encode(context.Background())
			doc := mustAnswer(t, raw, err)
			if want := []string{fill + tt.left, "…"}; !slices.Equal(doc.Messages, want) {
				t.Errorf("messages = %q\nwant       %q", doc.Messages, want)
			}
			again := filterAgain(t, raw)
			if again != string(raw) {
				t.Errorf("a second pass changes the answer to %s", again)
			}
			if n := utf8.RuneCountInString(messagesList(t, []byte(again))); n > 1000 {
				t.Errorf("the list has %d characters after the second pass", n)
			}
		})
	}
}

// TestCutFiltered cuts a text full of secrets at every length: the result
// keeps to the limit and a second pass changes nothing in it.
func TestCutFiltered(t *testing.T) {
	o := secretfilter.Options{ToolOutput: true}
	text, err := secretfilter.Text("near password="+testPassword+" Authorization: Bearer "+testRandom+
		" at https://zebra:"+testPassword+"@db.example.test/x key "+testToken+" api_key: \""+testRandom+
		"\" {\"secret\":\""+testPassword+"\"} "+testTraceID+" end", o)
	if err != nil {
		t.Fatal(err)
	}
	for n := range len(text) + 1 {
		got, err := cutFiltered(text, func(string) int { return n })
		if err != nil {
			t.Fatal(err)
		}
		if utf8.RuneCountInString(got) > n {
			t.Errorf("cut at %d: %d characters", n, utf8.RuneCountInString(got))
		}
		if again, err := secretfilter.Text(got, o); err != nil || again != got {
			t.Errorf("cut at %d: %q\na second pass gives %q, %v", n, got, again, err)
		}
	}
}

// TestCutFilteredEnds checks that cutFiltered gives up, and shows nothing,
// when the text still does not fit after 8 cuts, whatever the filter does.
func TestCutFilteredEnds(t *testing.T) {
	text := strings.Repeat("a ", 50)
	for _, tt := range []struct {
		name  string
		cuts  int // how many calls of fit ask for one character less
		want  string
		calls int
	}{
		{"fits at once", 0, text, 1},
		{"fits after the last cut", 8, text[:len(text)-8], 9},
		{"one cut too many", 9, "", 9},
		{"never fits", 1000, "", 9},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			got, err := cutFiltered(text, func(s string) int {
				calls++
				if calls > tt.cuts {
					return len(s)
				}
				return len(s) - 1
			})
			if err != nil || got != tt.want || calls != tt.calls {
				t.Errorf("got %q, %v after %d calls, want %q after %d", got, err, calls, tt.want, tt.calls)
			}
		})
	}
}

func TestMessageThatCannotBeFiltered(t *testing.T) {
	raw, err := answer{messages: []string{strings.Repeat("a", secretfilter.MaxInput+1)}}.encode(context.Background())
	if raw != nil || !errors.Is(err, secretfilter.ErrInput) {
		t.Errorf("err = %v, want one that wraps ErrInput", err)
	}
}

// TestMessageDoesNotMaskItsNeighbours checks that a message that ends in the
// start of a secret changes nothing after it, on the second pass too.
func TestMessageDoesNotMaskItsNeighbours(t *testing.T) {
	raw, err := answer{
		messages: []string{`password="`, "slow"}, notes: []string{noteLimit}, rows: rawRows(`{"host":"web-1"}`),
	}.encode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := `"slow"],"notes":["` + noteLimit + `"],"row_count":1,"offset":0,"rows":[{"host":"web-1"}]}`
	for _, got := range []string{string(raw), filterAgain(t, raw)} {
		if !strings.HasSuffix(got, want) {
			t.Errorf("answer = %s, want it to end in %s", got, want)
		}
	}
}

// TestAnswerBounds checks the size of the fullest answer (ADR 0022 decision
// 5).
func TestAnswerBounds(t *testing.T) {
	const maxInt = int(^uint(0) >> 1)
	a := answer{
		since: formatMillis(testNow.UnixMilli()), until: formatMillis(testNow.UnixMilli()),
		messages: []string{strings.Repeat("\x01 slow é", 5000)},
		notes:    []string{noteLimit, noteRenames, noteManyRows, noteManyEntities},
		offset:   maxInt,
	}
	raw, err := a.encode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := besideRows(t, raw); n > 1950 { // next_offset takes up to 35 more
		t.Errorf("%d characters beside the rows, want at most 2,000", n)
	}

	a.offset = 0
	for range 100 {
		a.rows = append(a.rows, json.RawMessage(rowOf(1000)))
	}
	if raw, err = a.encode(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCount(raw); n > 30_100 || n < 28_000 {
		t.Errorf("a full answer has %d characters, want at most 30,100", n)
	}
	if again := filterAgain(t, raw); again != string(raw) {
		t.Error("a second filter pass changes the answer")
	}
}
