package zerowire

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// The fixture and the variants below are synthetic (ADR 0018 decision
// 13): invented slugs, titles, text and ids in the real feed's structure.

const linkPrefix = "https://radar.cloudflare.com/zero-wire/"

// feedXML wraps items in the feed's rss and channel, with the namespaces
// the real feed declares and a channel atom:link.
func feedXML(items ...string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom" xmlns:content="http://purl.org/rss/1.0/modules/content/" xmlns:dc="http://purl.org/dc/elements/1.1/">
<channel>
<title>Synthetic</title>
<link>https://radar.cloudflare.com/zero-wire</link>
<atom:link href="https://radar.cloudflare.com/zero-wire/feed" rel="self" type="application/rss+xml"/>
` + strings.Join(items, "\n") + `
</channel>
</rss>
`
}

// tItem is one synthetic item; empty fields are left out.
type tItem struct {
	title, link, pubDate, desc, encoded string
}

func (it tItem) xml() string {
	var b strings.Builder
	b.WriteString("<item>")
	if it.title != "" {
		b.WriteString("<title>" + it.title + "</title>")
	}
	if it.link != "" {
		b.WriteString("<link>" + it.link + "</link>")
	}
	b.WriteString("<guid isPermaLink=\"false\">x@2026-12-01</guid>")
	if it.pubDate != "" {
		b.WriteString("<pubDate>" + it.pubDate + "</pubDate>")
	}
	b.WriteString("<dc:creator>Example Team</dc:creator>")
	if it.desc != "" {
		b.WriteString("<description>" + it.desc + "</description>")
	}
	if it.encoded != "" {
		b.WriteString("<content:encoded><![CDATA[" + it.encoded + "]]></content:encoded>")
	}
	b.WriteString("<category>Example</category></item>")
	return b.String()
}

// good returns a valid item with slug and the given CVE id in its
// description.
func good(slug, id string) tItem {
	return tItem{
		title:   "Briefing " + slug,
		link:    linkPrefix + slug,
		pubDate: "Tue, 01 Dec 2026 09:00:00 GMT",
		desc:    "Names " + id + ".",
	}
}

func parseString(s string) (cve.FeedResult, *cve.FeedError) {
	return parse(strings.NewReader(s))
}

func mustParse(t *testing.T, s string) cve.FeedResult {
	t.Helper()
	res, ferr := parseString(s)
	if ferr != nil {
		t.Fatalf("parse: %v (%+v)", ferr, ferr)
	}
	return res
}

func wantFailure(t *testing.T, s, outcome string) cve.FeedError {
	t.Helper()
	res, ferr := parseString(s)
	if ferr == nil {
		t.Fatalf("parse kept %+v, want %s", res, outcome)
	}
	if ferr.Outcome != outcome || ferr.Class != "" {
		t.Fatalf("outcome = %q class %q, want %q", ferr.Outcome, ferr.Class, outcome)
	}
	if res.Briefings != nil || res.Kept != 0 || res.Dropped != 0 || res.Pairs != 0 {
		t.Fatalf("a failure kept %+v", res)
	}
	return *ferr
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/feed.xml")
	if err != nil {
		t.Fatal(err)
	}
	res := mustParse(t, string(b))
	want := cve.FeedResult{
		Briefings: []cve.Briefing{
			{
				Slug:       "sample-widget-server-heap-overflow",
				Title:      "Sample Widget Server: heap overflow in the request parser",
				ReviewedAt: utc("2026-12-09T14:30:00Z"),
				CVEs:       []string{"CVE-2026-90001", "CVE-2026-90002"},
			},
			{
				Slug:       "gadget-toolkit-two-flaws",
				Title:      "Gadget Toolkit release fixes two flaws",
				ReviewedAt: utc("2026-11-20T01:15:00Z"),
				CVEs:       []string{"CVE-2026-90003", "CVE-2026-9000400"},
			},
		},
		// GHSA-only, another host, and the earlier review of a slug.
		Kept: 2, Dropped: 3, Pairs: 4,
	}
	if !reflect.DeepEqual(res, want) {
		t.Fatalf("got  %+v\nwant %+v", res, want)
	}
	for _, b := range res.Briefings {
		if b.ReviewedAt.Location() != time.UTC {
			t.Fatalf("%s: ReviewedAt in %v, want UTC", b.Slug, b.ReviewedAt.Location())
		}
	}
}

func TestParseRefusesDirectives(t *testing.T) {
	cases := map[string]string{
		"doctype": `<?xml version="1.0"?>
<!DOCTYPE rss [<!ENTITY x "CVE-2026-1234">]>
` + strings.TrimPrefix(feedXML(good("a", "CVE-2026-1234").xml()), `<?xml version="1.0" encoding="UTF-8"?>`),
		"directive inside channel": strings.Replace(feedXML(good("a", "CVE-2026-1234").xml()), "<channel>", "<channel><!ELEMENT item ANY>", 1),
		"undefined entity":         feedXML(good("a", "CVE-2026-1234 &x;").xml()),
		"non UTF-8 encoding":       strings.Replace(feedXML(good("a", "CVE-2026-1234").xml()), "UTF-8", "ISO-8859-1", 1),
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) { wantFailure(t, s, "parse") })
	}
}

func TestParseDepth(t *testing.T) {
	// rss is level 1, channel 2, item 3, description 4: 12 more levels
	// reach 16, 13 reach 17.
	nest := func(n int) string {
		return strings.Repeat("<x>", n) + "CVE-2026-1234" + strings.Repeat("</x>", n)
	}
	it := good("deep", "")
	it.desc = nest(12)
	res := mustParse(t, feedXML(it.xml()))
	if res.Kept != 1 || !reflect.DeepEqual(res.Briefings[0].CVEs, []string{"CVE-2026-1234"}) {
		t.Fatalf("depth 16: %+v", res)
	}
	it.desc = nest(13)
	wantFailure(t, feedXML(it.xml()), "parse")
}

func TestParseItemCount(t *testing.T) {
	items := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = good(fmt.Sprintf("item-%03d", i), fmt.Sprintf("CVE-2026-%05d", 10000+i)).xml()
		}
		return out
	}
	res := mustParse(t, feedXML(items(500)...))
	if res.Kept != 500 || res.Pairs != 500 {
		t.Fatalf("500 items: kept %d pairs %d", res.Kept, res.Pairs)
	}
	ferr := wantFailure(t, feedXML(items(501)...), "parse")
	if ferr.Kept != 500 {
		t.Fatalf("counts at failure: %+v, want 500 kept", ferr)
	}
	// Dropped items count toward the cap too.
	bad := items(501)
	bad[0] = tItem{title: "no link", desc: "CVE-2026-1234"}.xml()
	wantFailure(t, feedXML(bad...), "parse")
}

// ids returns n distinct ids starting at CVE-<year>-<from>.
func ids(year, from, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "CVE-%d-%d ", year, from+i)
	}
	return b.String()
}

func TestParsePairCount(t *testing.T) {
	items := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			it := good(fmt.Sprintf("pairs-%02d", i), "")
			it.desc = ids(2026, 10000+i*100, 100)
			out[i] = it.xml()
		}
		return out
	}
	res := mustParse(t, feedXML(items(50)...))
	if res.Kept != 50 || res.Pairs != 5000 {
		t.Fatalf("5,000 pairs: kept %d pairs %d", res.Kept, res.Pairs)
	}
	ferr := wantFailure(t, feedXML(append(items(50), good("one-more", "CVE-2025-1234").xml())...), "parse")
	if ferr.Kept != 50 || ferr.Pairs != 5001 {
		t.Fatalf("counts at failure: %+v", ferr)
	}
	// A replaced duplicate's pairs are taken back before the check.
	dup := items(50)
	later := good("pairs-00", "")
	later.pubDate = "Wed, 02 Dec 2026 09:00:00 GMT"
	later.desc = ids(2024, 10000, 100)
	res = mustParse(t, feedXML(append(dup, later.xml())...))
	if res.Kept != 50 || res.Pairs != 5000 || res.Dropped != 1 {
		t.Fatalf("replaced duplicate: kept %d pairs %d dropped %d", res.Kept, res.Pairs, res.Dropped)
	}
	// A replacement that names more ids can pass the cap.
	grow := items(49)
	small := good("small", "")
	small.desc = ids(2023, 10000, 99)
	grow = append(grow, small.xml(), good("one", "CVE-2022-1234").xml())
	small.pubDate = "Wed, 02 Dec 2026 09:00:00 GMT"
	small.desc = ids(2023, 10000, 100)
	ferr = wantFailure(t, feedXML(append(grow, small.xml())...), "parse")
	if ferr.Pairs != 5001 {
		t.Fatalf("counts at failure: %+v", ferr)
	}
}

func TestParseTruncatedKeepsNothing(t *testing.T) {
	full := feedXML(good("a", "CVE-2026-1234").xml(), good("b", "CVE-2026-5678").xml())
	second := strings.Index(full, "</item>") + len("</item>")
	cut := full[:second+len("\n<item><title>Brief")]
	ferr := wantFailure(t, cut, "parse")
	if ferr.Kept != 1 {
		t.Fatalf("counts at failure: %+v, want the one item read", ferr)
	}
	wantFailure(t, "", "parse")
	wantFailure(t, strings.TrimSuffix(strings.TrimSpace(full), "</rss>"), "parse")
}

func TestParseRootAndChannel(t *testing.T) {
	it := good("a", "CVE-2026-1234").xml()
	cases := map[string]string{
		"feed root":       `<feed><channel>` + it + `</channel></feed>`,
		"namespaced rss":  `<rss xmlns="http://example.com/ns"><channel>` + it + `</channel></rss>`,
		"no channel":      `<rss version="2.0">` + it + `</rss>`,
		"two channels":    `<rss version="2.0"><channel>` + it + `</channel><channel></channel></rss>`,
		"text after root": feedXML(it) + `<rss/>`,
	}
	for name, s := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "text after root" {
				// Parsing ends with rss; what follows is not read as XML.
				if res := mustParse(t, s); res.Kept != 1 {
					t.Fatalf("kept %d", res.Kept)
				}
				return
			}
			wantFailure(t, s, "parse")
		})
	}
	// An item outside channel, or nested in another element, is not an
	// item.
	res := mustParse(t, `<rss><channel>`+it+`<x>`+good("b", "CVE-2026-5678").xml()+`</x></channel>`+good("c", "CVE-2026-9999").xml()+`</rss>`)
	if res.Kept != 1 || res.Dropped != 0 || res.Briefings[0].Slug != "a" {
		t.Fatalf("got %+v", res)
	}
}

func TestParseAtomLinkIsNeverTheLink(t *testing.T) {
	atom := `<atom:link href="` + linkPrefix + `atom-slug" rel="alternate"/>`
	withPlain := strings.Replace(good("plain-slug", "CVE-2026-1234").xml(), "<title>", atom+"<title>", 1)
	onlyAtom := strings.Replace(tItem{title: "t", pubDate: "Tue, 01 Dec 2026 09:00:00 GMT", desc: "CVE-2026-5678"}.xml(),
		"<title>", `<atom:link>`+linkPrefix+`atom-only</atom:link>`+"<title>", 1)
	res := mustParse(t, feedXML(withPlain, onlyAtom))
	if res.Kept != 1 || res.Dropped != 1 || res.Briefings[0].Slug != "plain-slug" {
		t.Fatalf("got %+v", res)
	}
	// An undeclared prefix is not the empty namespace either.
	wantFailure(t, feedXML(strings.ReplaceAll(onlyAtom, "atom:link", "foo:link")), "no_items")
}

func TestParseFirstOccurrenceWins(t *testing.T) {
	it := `<item>
<title>  First title  </title><title>Second title CVE-2026-2222</title>
<link> ` + linkPrefix + `first-slug </link><link>` + linkPrefix + `second-slug</link>
<pubDate>Tue, 01 Dec 2026 09:00:00 GMT</pubDate><pubDate>Wed, 02 Dec 2026 09:00:00 GMT</pubDate>
<description>CVE-2026-1111</description><description>CVE-2026-3333</description>
<content:encoded>CVE-2026-4444</content:encoded><content:encoded>CVE-2026-5555</content:encoded>
</item>`
	res := mustParse(t, feedXML(it))
	want := []cve.Briefing{{
		Slug:       "first-slug",
		Title:      "First title",
		ReviewedAt: utc("2026-12-01T09:00:00Z"),
		CVEs:       []string{"CVE-2026-1111", "CVE-2026-4444"},
	}}
	if !reflect.DeepEqual(res.Briefings, want) {
		t.Fatalf("got %+v", res.Briefings)
	}
	// An empty first occurrence still wins.
	it2 := strings.Replace(good("empty-first", "CVE-2026-1234").xml(), "<title>", "<title></title><title>", 1)
	if res := mustParse(t, feedXML(good("x", "CVE-2026-1000").xml(), it2)); res.Kept != 1 || res.Dropped != 1 {
		t.Fatalf("empty first title: %+v", res)
	}
}

func TestParseLinkRules(t *testing.T) {
	slug128 := "a" + strings.Repeat("b", 127)
	cases := []struct {
		link string
		slug string // "" when dropped
	}{
		{linkPrefix + "widget-flaw-2026", "widget-flaw-2026"},
		{"  " + linkPrefix + "trimmed  ", "trimmed"},
		{linkPrefix + "0day", "0day"},
		{linkPrefix + slug128, slug128},
		{linkPrefix + slug128 + "c", ""},
		{linkPrefix + "-leading-dash", ""},
		{linkPrefix + "Upper", ""},
		{linkPrefix + "under_score", ""},
		{linkPrefix + "trailing/", ""},
		{linkPrefix + "a/b", ""},
		{linkPrefix + "q?x=1", ""},
		{linkPrefix + "frag#x", ""},
		{linkPrefix, ""},
		{"http://radar.cloudflare.com/zero-wire/plain-http", ""},
		{"https://example.com/zero-wire/other-host", ""},
		{"https://radar.cloudflare.com.example.com/zero-wire/look-alike", ""},
		{"https://radar.cloudflare.com/zero-wire-x/near", ""},
		{"HTTPS://radar.cloudflare.com/zero-wire/case", ""},
		{"https://radar.cloudflare.com:443/zero-wire/port", ""},
		{"https://radar.cloudflare.com/zero-wire/%61", ""},
	}
	for _, c := range cases {
		t.Run(c.link, func(t *testing.T) {
			it := good("x", "CVE-2026-1234")
			it.link = c.link
			res, ferr := parseString(feedXML(it.xml()))
			if c.slug == "" {
				if ferr == nil || ferr.Outcome != "no_items" || ferr.Dropped != 1 {
					t.Fatalf("kept %+v, err %v", res, ferr)
				}
				return
			}
			if ferr != nil || len(res.Briefings) != 1 || res.Briefings[0].Slug != c.slug {
				t.Fatalf("got %+v, err %v; want slug %q", res, ferr, c.slug)
			}
		})
	}
}

func TestParsePubDate(t *testing.T) {
	cases := []struct {
		date string
		want string // "" when dropped
	}{
		{"Tue, 01 Dec 2026 09:00:00 GMT", "2026-12-01T09:00:00Z"},
		{"Tue, 01 Dec 2026 09:00:00 UTC", "2026-12-01T09:00:00Z"},
		{"Tue, 01 Dec 2026 09:00:00 +0700", "2026-12-01T02:00:00Z"},
		{"Mon, 30 Nov 2026 22:30:00 -0130", "2026-12-01T00:00:00Z"},
		{"Tue, 01 Dec 2026 09:00:00 +0000", "2026-12-01T09:00:00Z"},
		{" Tue, 01 Dec 2026 09:00:00 GMT ", "2026-12-01T09:00:00Z"},
		{"Tue, 01 Dec 2026 09:00:00 PST", ""},
		{"Tue, 01 Dec 2026 09:00:00 EST", ""},
		{"Tue, 01 Dec 2026 09:00:00 Z", ""},
		{"Tue, 01 Dec 2026 09:00:00 gmt", ""},
		{"Tue, 01 Dec 2026 09:00:00", ""},
		{"2026-12-01T09:00:00Z", ""},
		{"Tue, 01 Dec 2026 25:00:00 GMT", ""},
		{"Tue, 01 Dec 2026 09:00:00 GMT extra", ""},
		{"", ""},
	}
	for _, c := range cases {
		t.Run(c.date, func(t *testing.T) {
			it := good("dated", "CVE-2026-1234")
			it.pubDate = c.date
			res, ferr := parseString(feedXML(it.xml()))
			if c.want == "" {
				if ferr == nil || ferr.Outcome != "no_items" {
					t.Fatalf("kept %+v, err %v", res, ferr)
				}
				return
			}
			if ferr != nil {
				t.Fatalf("err %v", ferr)
			}
			got := res.Briefings[0].ReviewedAt
			if !got.Equal(utc(c.want)) || got.Location() != time.UTC {
				t.Fatalf("ReviewedAt = %v, want %s in UTC", got, c.want)
			}
		})
	}
}

func TestParseTitle(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes
	cases := []struct {
		name, title, want string // want "" when dropped
	}{
		{"plain", "Widget flaw", "Widget flaw"},
		{"trimmed", " \n Widget flaw \t", "Widget flaw"},
		{"Cc removed", "Widget\tflaw\r\nnow", "Widgetflawnow"},
		{"Cf removed", "Wid\u200bget\u00ad flaw\ufeff", "Widget flaw"},
		{"Zl and Zp removed", "Widget\u2028 flaw\u2029", "Widget flaw"},
		{"entities decoded", "Widget &amp; gadget &lt;3", "Widget & gadget <3"},
		{"cut at 300 bytes", long, strings.Repeat("é", 150) + "…"},
		{"cut at a rune boundary", "a" + long, "a" + strings.Repeat("é", 149) + "…"},
		{"exactly 300 bytes kept", strings.Repeat("x", 300), strings.Repeat("x", 300)},
		{"empty", "", ""},
		{"only format characters", "\u200b\u200b", ""},
		{"only spaces after cleaning", "\u200b \u200b", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			it := good("titled", "CVE-2026-1234")
			it.title = c.title
			if c.title == "" {
				it.title = ""
				it = tItem{link: it.link, pubDate: it.pubDate, desc: it.desc}
			}
			res, ferr := parseString(feedXML(it.xml()))
			if c.want == "" {
				if ferr == nil || ferr.Outcome != "no_items" {
					t.Fatalf("kept %+v, err %v", res, ferr)
				}
				return
			}
			if ferr != nil {
				t.Fatalf("err %v", ferr)
			}
			if got := res.Briefings[0].Title; got != c.want {
				t.Fatalf("title = %q, want %q", got, c.want)
			}
		})
	}
	t.Run("invalid UTF-8 fails the feed", func(t *testing.T) {
		it := good("bad-utf8", "CVE-2026-1234")
		it.title = "Widget \xff flaw"
		wantFailure(t, feedXML(good("ok", "CVE-2026-1000").xml(), it.xml()), "parse")
	})
}

func TestCVEIDs(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"CVE-2026-1234", []string{"CVE-2026-1234"}},
		{"cve-2026-1234", []string{"CVE-2026-1234"}},
		{"Cve-2026-1234567", []string{"CVE-2026-1234567"}},
		{"xCVE-2026-1234", nil},
		{"9CVE-2026-1234", nil},
		{"CVE-2026-12345678", nil},
		{"CVE-2026-123", nil},
		{"CVE-2026-1234x", nil},
		{"CVE-2026-1234Z", nil},
		{"CVE-26-1234", nil},
		{"CVE-20266-1234", nil},
		{"CVE_2026_1234", nil},
		{"CVE-2026-", nil},
		{"CVE-", nil},
		{"(CVE-2026-1234)", []string{"CVE-2026-1234"}},
		{"_CVE-2026-1234_", []string{"CVE-2026-1234"}},
		{"CVE-2026-1234-5678", []string{"CVE-2026-1234"}},
		{"éCVE-2026-1234é", []string{"CVE-2026-1234"}},
		{"<b>CVE-2026-1234</b>,CVE-2026-1235;cve-2026-1234", []string{"CVE-2026-1234", "CVE-2026-1235"}},
		{"CVE-2026-1234CVE-2026-1235", nil},
		{"CCVE-2026-1234 CVE-2026-5555", []string{"CVE-2026-5555"}},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := cveIDs(c.text); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("cveIDs(%q) = %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestParseCVEOrderAndCap(t *testing.T) {
	it := tItem{
		title:   "Widget CVE-2026-3000 flaw",
		link:    linkPrefix + "ordered",
		pubDate: "Tue, 01 Dec 2026 09:00:00 GMT",
		desc:    "CVE-2026-2000 and cve-2026-3000",
		encoded: "<p>CVE-2026-1000, CVE-2026-2000</p>",
	}
	// The elements are written encoded first; reading order is still
	// title, description, encoded.
	x := it.xml()
	enc := x[strings.Index(x, "<content:encoded>"):strings.Index(x, "<category>")]
	x = strings.Replace(x, enc, "", 1)
	x = strings.Replace(x, "<item>", "<item>"+enc, 1)
	res := mustParse(t, feedXML(x))
	if want := []string{"CVE-2026-3000", "CVE-2026-2000", "CVE-2026-1000"}; !reflect.DeepEqual(res.Briefings[0].CVEs, want) {
		t.Fatalf("CVEs = %q, want %q", res.Briefings[0].CVEs, want)
	}

	capped := good("capped", "")
	capped.desc = ids(2026, 10000, 60) + ids(2026, 10000, 10)
	capped.encoded = ids(2026, 10060, 41)
	res = mustParse(t, feedXML(capped.xml()))
	got := res.Briefings[0].CVEs
	if len(got) != 100 || got[0] != "CVE-2026-10000" || got[99] != "CVE-2026-10099" || res.Pairs != 100 {
		t.Fatalf("kept %d ids (%s … %s), pairs %d", len(got), got[0], got[len(got)-1], res.Pairs)
	}
}

func TestParseDuplicateSlugKeepsLaterPubDate(t *testing.T) {
	older := good("dup", "CVE-2026-1111")
	older.title = "Older"
	newer := good("dup", "CVE-2026-2222")
	newer.title = "Newer"
	newer.pubDate = "Wed, 02 Dec 2026 09:00:00 GMT"
	other := good("other", "CVE-2026-3333")
	for _, order := range [][]tItem{{older, other, newer}, {newer, other, older}} {
		xs := make([]string, len(order))
		for i, it := range order {
			xs[i] = it.xml()
		}
		res := mustParse(t, feedXML(xs...))
		if res.Kept != 2 || res.Dropped != 1 || res.Pairs != 2 {
			t.Fatalf("counts %+v", res)
		}
		b := res.Briefings[0]
		if b.Slug != "dup" || b.Title != "Newer" || !reflect.DeepEqual(b.CVEs, []string{"CVE-2026-2222"}) {
			t.Fatalf("kept %+v", b)
		}
	}
	// The same pubDate keeps the first.
	same := newer
	same.title = "Same date"
	res := mustParse(t, feedXML(newer.xml(), same.xml()))
	if res.Kept != 1 || res.Briefings[0].Title != "Newer" {
		t.Fatalf("same date: %+v", res)
	}
}

func TestParseNoItems(t *testing.T) {
	noID := good("no-id", "GHSA-aaaa-bbbb-cccc")
	ferr := wantFailure(t, feedXML(noID.xml(), tItem{title: "bare"}.xml()), "no_items")
	if ferr.Dropped != 2 || ferr.Kept != 0 || ferr.Pairs != 0 {
		t.Fatalf("counts %+v", ferr)
	}
	wantFailure(t, feedXML(), "no_items")
}

func TestParseCounts(t *testing.T) {
	two := good("two", "CVE-2026-1111")
	two.encoded = "CVE-2026-2222"
	res := mustParse(t, feedXML(
		good("one", "CVE-2026-1234").xml(),
		two.xml(),
		tItem{title: "dropped"}.xml(),
	))
	if res.Kept != 2 || res.Dropped != 1 || res.Pairs != 3 || len(res.Briefings) != 2 {
		t.Fatalf("counts %+v", res)
	}
}
