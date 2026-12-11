package zerowire

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// The bounds and shapes of ADR 0018 decision 6.
const (
	// maxDepth is the deepest element level; rss is level 1.
	maxDepth = 16
	// maxItems is the most item elements in the channel, kept or not.
	maxItems = 500
	// maxPairs is the most kept (CVE id, slug) pairs.
	maxPairs = 5000
	// maxItemCVEs is the most distinct CVE ids kept per item.
	maxItemCVEs = 100
	// maxTitleBytes is where a title is cut, before its "…".
	maxTitleBytes = 300
	// maxSlugBytes is the longest slug.
	maxSlugBytes = 128

	// briefingPrefix is what a kept item's link is, before its slug.
	briefingPrefix = "https://radar.cloudflare.com/zero-wire/"
	// contentNS is the namespace of content:encoded.
	contentNS = "http://purl.org/rss/1.0/modules/content/"
)

// errBadFeed ends a parse that fails the whole feed; parse reports it as
// the parse outcome.
var errBadFeed = errors.New("bad feed")

// field is an item child element the parser reads.
type field int

const (
	fieldNone field = iota
	fieldTitle
	fieldLink
	fieldPubDate
	fieldDescription
	fieldEncoded
	numFields
)

// fieldOf returns the item field name is, matched by namespace and local
// name, or fieldNone.
func fieldOf(name xml.Name) field {
	switch name.Space {
	case "":
		switch name.Local {
		case "title":
			return fieldTitle
		case "link":
			return fieldLink
		case "pubDate":
			return fieldPubDate
		case "description":
			return fieldDescription
		}
	case contentNS:
		if name.Local == "encoded" {
			return fieldEncoded
		}
	}
	return fieldNone
}

// plain reports whether name is local in no namespace.
func plain(name xml.Name, local string) bool {
	return name.Space == "" && name.Local == local
}

// item holds the first occurrence of each field of one item, trimmed.
type item struct {
	seen [numFields]bool
	text [numFields]string
}

// parser holds what one parse keeps.
type parser struct {
	res    cve.FeedResult
	bySlug map[string]int
	items  int
}

// parse reads one feed from r in a single pass of tokens (ADR 0018
// decision 6). A failure returns an empty result and a FeedError with
// outcome parse or no_items and the counts reached.
func parse(r io.Reader) (cve.FeedResult, *cve.FeedError) {
	d := xml.NewDecoder(r)
	d.Strict = true
	d.CharsetReader = nil
	d.Entity = nil
	p := &parser{bySlug: make(map[string]int)}
	if err := p.run(d); err != nil {
		return cve.FeedResult{}, p.fail(outcomeParse)
	}
	if p.res.Kept == 0 {
		return cve.FeedResult{}, p.fail(outcomeNoItems)
	}
	return p.res, nil
}

func (p *parser) fail(outcome string) *cve.FeedError {
	return &cve.FeedError{Outcome: outcome, Kept: p.res.Kept, Dropped: p.res.Dropped, Pairs: p.res.Pairs}
}

// run reads tokens up to the end of rss. Any decoder error, io.EOF
// included, comes before it and fails the feed.
func (p *parser) run(d *xml.Decoder) error {
	var (
		depth     int
		channels  int
		inChannel bool
		cur       *item
		capField  = fieldNone
		capDepth  int
		buf       strings.Builder
	)
	for {
		tok, err := d.Token()
		if err != nil {
			return errBadFeed
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return errBadFeed
			}
			switch {
			case depth == 1:
				if !plain(t.Name, "rss") {
					return errBadFeed
				}
			case depth == 2:
				if plain(t.Name, "channel") {
					if channels++; channels > 1 {
						return errBadFeed
					}
					inChannel = true
				}
			case depth == 3 && inChannel:
				if plain(t.Name, "item") {
					if p.items++; p.items > maxItems {
						return errBadFeed
					}
					cur = &item{}
				}
			case depth == 4 && cur != nil:
				if f := fieldOf(t.Name); f != fieldNone && !cur.seen[f] {
					cur.seen[f] = true
					capField, capDepth = f, depth
					buf.Reset()
				}
			}
		case xml.EndElement:
			switch {
			case capField != fieldNone && depth == capDepth:
				cur.text[capField] = strings.TrimSpace(buf.String())
				capField = fieldNone
				buf.Reset()
			case depth == 3 && cur != nil:
				if err := p.finish(cur); err != nil {
					return err
				}
				cur = nil
			case depth == 2:
				inChannel = false
			case depth == 1:
				if channels != 1 {
					return errBadFeed
				}
				return nil
			}
			depth--
		case xml.CharData:
			if capField != fieldNone {
				buf.Write(t)
			}
		case xml.Directive:
			return errBadFeed
		}
	}
}

// finish keeps or drops one ended item, keeping the later pubDate of two
// items with one slug, and fails the feed on a title that is not valid
// UTF-8 or past maxPairs kept pairs.
func (p *parser) finish(it *item) error {
	if !utf8.ValidString(it.text[fieldTitle]) {
		return errBadFeed
	}
	b, ok := briefing(it)
	if !ok {
		p.res.Dropped++
		return nil
	}
	if i, dup := p.bySlug[b.Slug]; dup {
		old := &p.res.Briefings[i]
		// One of the two is dropped either way.
		p.res.Dropped++
		if !b.ReviewedAt.After(old.ReviewedAt) {
			return nil
		}
		p.res.Pairs += len(b.CVEs) - len(old.CVEs)
		*old = b
		if p.res.Pairs > maxPairs {
			return errBadFeed
		}
		return nil
	}
	if p.res.Pairs += len(b.CVEs); p.res.Pairs > maxPairs {
		return errBadFeed
	}
	p.bySlug[b.Slug] = len(p.res.Briefings)
	p.res.Briefings = append(p.res.Briefings, b)
	p.res.Kept++
	return nil
}

// briefing returns the briefing an item makes, or false when the item is
// dropped (ADR 0018 decision 6).
func briefing(it *item) (cve.Briefing, bool) {
	slug, ok := slugOf(it.text[fieldLink])
	if !ok {
		return cve.Briefing{}, false
	}
	at, ok := reviewedAt(it.text[fieldPubDate])
	if !ok {
		return cve.Briefing{}, false
	}
	title := strings.TrimSpace(cve.CleanSummary(it.text[fieldTitle], maxTitleBytes))
	if title == "" {
		return cve.Briefing{}, false
	}
	ids := cveIDs(it.text[fieldTitle], it.text[fieldDescription], it.text[fieldEncoded])
	if len(ids) == 0 {
		return cve.Briefing{}, false
	}
	return cve.Briefing{Slug: slug, Title: title, ReviewedAt: at, CVEs: ids}, true
}

// slugOf returns the slug of a briefing link: exactly briefingPrefix
// followed by [a-z0-9][a-z0-9-]{0,127}.
func slugOf(link string) (string, bool) {
	slug, ok := strings.CutPrefix(link, briefingPrefix)
	if !ok || slug == "" || len(slug) > maxSlugBytes {
		return "", false
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0 {
			continue
		}
		return "", false
	}
	return slug, true
}

// reviewedAt parses a pubDate in RFC 1123 whose zone is GMT, UTC or a
// numeric offset, and returns the instant in UTC. Any other zone fails:
// Go's own RFC1123 layout would read an unknown abbreviation as UTC.
func reviewedAt(s string) (time.Time, bool) {
	i := strings.LastIndexByte(s, ' ')
	if i < 0 {
		return time.Time{}, false
	}
	switch s[i+1:] {
	case "GMT", "UTC":
		s = s[:i] + " +0000"
	}
	t, err := time.Parse(time.RFC1123Z, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// cveIDs returns the first maxItemCVEs distinct CVE ids in texts, in
// reading order, upper case: CVE-[0-9]{4}-[0-9]{4,7}, case-insensitive,
// with no ASCII letter or digit on either side (ADR 0018 decision 6).
func cveIDs(texts ...string) []string {
	var out []string
	var seen map[string]struct{}
	for _, s := range texts {
		for i := 0; i+len("CVE-0000-0000") <= len(s); i++ {
			if c := s[i]; c != 'C' && c != 'c' {
				continue
			}
			if !strings.EqualFold(s[i:i+4], "CVE-") || i > 0 && alnum(s[i-1]) {
				continue
			}
			id, ok := cveAt(s, i)
			if !ok {
				continue
			}
			if seen == nil {
				seen = make(map[string]struct{})
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
			if len(out) == maxItemCVEs {
				return out
			}
		}
	}
	return out
}

// cveAt returns the CVE id starting at s[i], whose first four bytes are
// "CVE-" in any case, upper-cased, or false.
func cveAt(s string, i int) (string, bool) {
	j := i + 4
	if j+5 > len(s) || digits(s[j:j+4]) != 4 || s[j+4] != '-' {
		return "", false
	}
	k := j + 5
	n := digits(s[k:])
	if n < 4 || n > 7 {
		return "", false
	}
	if end := k + n; end < len(s) && alnum(s[end]) {
		return "", false
	}
	return "CVE-" + s[j:k+n], true
}

// digits returns how many ASCII digits s starts with.
func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

// alnum reports whether c is an ASCII letter or digit.
func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
