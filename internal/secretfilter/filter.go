package secretfilter

import (
	"errors"
	"strings"
)

// MaxInput is the largest input the filter accepts, in bytes: 4 MiB
// (ADR 0012 §10). Callers bound what they read before filtering.
const MaxInput = 4 << 20

// The filter's two errors (ADR 0012 §10 and §12). Their texts are fixed and
// never quote input, and neither ever comes with output.
var (
	// ErrInput reports input the filter refuses for good: over MaxInput,
	// or invalid JSON, or a range View.Slice refuses. The same input fails
	// again, so the caller refuses it (UC-13 answers 400).
	ErrInput = errors.New("secretfilter: input refused")
	// ErrInternal reports any other failure, a recovered panic included.
	// The caller drops the tool result or stores and sends nothing.
	ErrInternal = errors.New("secretfilter: internal failure")
)

// Options carries the caller's exemptions from the entropy rule
// (ADR 0012 §10). Alert payloads, reports and job error texts pass the zero
// value.
type Options struct {
	// ToolOutput marks the input as a tool's output: 40-character
	// hexadecimal strings (commit SHAs) skip the entropy rule.
	ToolOutput bool
	// Identifiers lists the tool's identifier fields as dotted key paths
	// (e.g. "traceId", "entity.guid"). It applies only to JSON and only when
	// ToolOutput is set; their values skip the entropy rule only.
	Identifiers []string
}

// textStages is the fixed order of ADR 0012 §11 for free text: private_key
// first, then the known formats with bearer, basic_auth and jwt before the
// rest, then connection_string, then secret values, then high_entropy.
var textStages = []stage{
	privateKeyStage,

	bearerStage,
	basicAuthStage,
	jwtStage,

	awsAccessKeyStage,
	githubTokenStage,
	gitlabTokenStage,
	azureKeyStage,
	azureClientSecretStage,
	googleAPIKeyStage,
	googleTokenStage,
	slackTokenStage,
	slackWebhookStage,
	newRelicKeyStage,

	connectionStringStage,
	secretStage,
	highEntropyStage,
}

// Text filters free text s and returns it with every match replaced by
// [REDACTED:<kind>] (ADR 0012 §10 and §11). Options.Identifiers does not
// apply to free text. On error the output is empty (ADR 0012 §12).
//
// The output may be longer than s, and longer than MaxInput, since a marker
// can be longer than the text it replaces; MaxInput bounds the input only.
func Text(s string, o Options) (string, error) {
	return run(s, o, textStages)
}

// run applies the stages to s in order and fails closed: input over MaxInput
// answers ErrInput, and a panic in any stage answers ErrInternal, both with
// no output.
func run(s string, o Options, stages []stage) (out string, err error) {
	if len(s) > MaxInput {
		return "", ErrInput
	}
	defer func() {
		if recover() != nil {
			out, err = "", ErrInternal
		}
	}()
	return applyStages(s, o, stages), nil
}

// applyStages applies the stages to s in order and returns the filtered
// text. A stage that fails panics; the caller recovers (run, JSON). A
// string that no stage can match is returned as it is, without allocating
// (see quiet).
func applyStages(s string, o Options, stages []stage) string {
	if quiet(s, stages) {
		return s
	}
	return join(runStages(s, o, stages))
}

// runStages applies the stages to s in order and returns its pieces, which
// cover s in order and without a gap (see rawLen). A stage that fails
// panics; the caller recovers.
func runStages(s string, o Options, stages []stage) []piece {
	ps := []piece{{text: s}}
	for i := range stages {
		ps = stages[i].apply(ps, o)
	}
	return ps
}

// quiet reports whether no stage can match s: s is shorter than the
// shortest high_entropy candidate (minEntropyLen), so that stage finds
// nothing, and no other stage's prefilter lets its find run. A stage other
// than high_entropy with no literals always runs, so s is then not quiet.
// The output for a quiet s is s itself, as the full pass would give it.
func quiet(s string, stages []stage) bool {
	if len(s) >= minEntropyLen {
		return false
	}
	for i := range stages {
		if stages[i].kind != highEntropyStage.kind && stages[i].present(s) {
			return false
		}
	}
	return true
}

// span is a byte range [start, end) of a piece's text that a stage replaces.
type span struct{ start, end int }

// stage finds one kind of secret (ADR 0012 §11).
type stage struct {
	// kind names the replacement: [REDACTED:<kind>].
	kind string
	// literals is the prefilter: find runs on a piece only when one of them
	// is in it. Empty means find always runs.
	literals []string
	// fold compares literals ignoring ASCII case; they are then lower case.
	fold bool
	// find returns the spans of s to replace, sorted, non-empty and not
	// overlapping. Spans that break this make the filter fail closed.
	find func(s string, o Options) []span
	// markers makes find run once on the whole text, each replaced piece
	// written as its [REDACTED:<kind>] marker, instead of once per free
	// piece; its spans are then cut to the free text (see applyJoined).
	markers bool
}

// piece is a part of the text being filtered: free text that later stages
// still see, or a replaced match (kind set) that no later stage sees.
type piece struct {
	text string
	kind string
	// raw is the length of the text a replaced match stood for, 0 for free
	// text (see rawLen).
	raw int
}

// present reports whether the stage's prefilter lets find run on s.
func (st *stage) present(s string) bool {
	if len(st.literals) == 0 {
		return true
	}
	for _, lit := range st.literals {
		if st.fold && containsFoldASCII(s, lit) || !st.fold && strings.Contains(s, lit) {
			return true
		}
	}
	return false
}

// apply runs the stage on every free piece of ps, or on the joined text
// when the stage reads markers, and splits the pieces it matches. ps is
// returned as it is when nothing matched.
func (st *stage) apply(ps []piece, o Options) []piece {
	if st.markers {
		return st.applyJoined(ps, o)
	}
	var out []piece // nil until the first match
	for i, p := range ps {
		var spans []span
		if p.kind == "" && st.present(p.text) {
			spans = st.find(p.text, o)
		}
		if len(spans) == 0 {
			if out != nil {
				out = append(out, p)
			}
			continue
		}
		if out == nil {
			out = make([]piece, 0, len(ps)+2*len(spans))
			out = append(out, ps[:i]...)
		}
		last := 0
		for _, sp := range spans {
			if sp.start < last || sp.end <= sp.start || sp.end > len(p.text) {
				panic("secretfilter: invalid span") // recovered by run as ErrInternal
			}
			if sp.start > last {
				out = append(out, piece{text: p.text[last:sp.start]})
			}
			out = append(out, piece{kind: st.kind, raw: sp.end - sp.start})
			last = sp.end
		}
		if last < len(p.text) {
			out = append(out, piece{text: p.text[last:]})
		}
	}
	if out == nil {
		return ps
	}
	return out
}

// applyJoined runs find once on the text as the output would show it, each
// replaced piece written as its marker, and replaces the free text its spans
// cover; the markers themselves are never replaced again (ADR 0012 §11). A
// value that runs across a replaced piece is so replaced on both sides of
// it (Cookie: a=b; auth=<jwt>; sid=x), and the stage reads the text the
// way a second pass over the output reads it: a scheme followed by a marker
// (ADR 0013 §4) and a run of adjacent markers (ADR 0013 §5) are seen as
// such, so a second pass changes nothing. The prefilter runs on the free
// pieces only, since a key the stage matches never lies inside a marker.
func (st *stage) applyJoined(ps []piece, o Options) []piece {
	present := false
	for _, p := range ps {
		if p.kind == "" && st.present(p.text) {
			present = true
			break
		}
	}
	if !present {
		return ps
	}
	s := join(ps)
	spans := st.find(s, o)
	if len(spans) == 0 {
		return ps
	}
	last := 0
	for _, sp := range spans {
		if sp.start < last || sp.end <= sp.start || sp.end > len(s) {
			panic("secretfilter: invalid span") // recovered by run as ErrInternal
		}
		last = sp.end
	}
	out := make([]piece, 0, len(ps)+2*len(spans))
	pos, k := 0, 0 // pos: where the piece starts in s; k: the next span
	for _, p := range ps {
		n := pieceLen(p)
		if p.kind != "" {
			out = append(out, p)
			pos += n
			continue
		}
		for k < len(spans) && spans[k].end <= pos {
			k++ // a span that lay inside a replaced piece only
		}
		done := 0
		for k < len(spans) && spans[k].start < pos+n {
			a, b := max(spans[k].start, pos)-pos, min(spans[k].end, pos+n)-pos
			if a > done {
				out = append(out, piece{text: p.text[done:a]})
			}
			out = append(out, piece{kind: st.kind, raw: b - a})
			done = b
			if spans[k].end > pos+n {
				break // the span goes on after this piece
			}
			k++
		}
		if done < n {
			out = append(out, piece{text: p.text[done:]})
		}
		pos += n
	}
	return out
}

// pieceLen returns the length of p as join writes it.
func pieceLen(p piece) int {
	if p.kind != "" {
		return len("[REDACTED:]") + len(p.kind)
	}
	return len(p.text)
}

// rawLen returns the length of the filter's input that p stands for.
func rawLen(p piece) int {
	if p.kind != "" {
		return p.raw
	}
	return len(p.text)
}

// join writes the pieces out with one builder, each replaced piece as
// [REDACTED:<kind>].
func join(ps []piece) string {
	if len(ps) == 1 && ps[0].kind == "" {
		return ps[0].text
	}
	n := 0
	for _, p := range ps {
		n += pieceLen(p)
	}
	var b strings.Builder
	b.Grow(n)
	for _, p := range ps {
		if p.kind != "" {
			b.WriteString("[REDACTED:")
			b.WriteString(p.kind)
			b.WriteByte(']')
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// containsFoldASCII reports whether s contains lower, comparing ASCII letters
// without case. lower must be lower case; other bytes compare exactly.
func containsFoldASCII(s, lower string) bool {
	if lower == "" {
		return true
	}
	first := lower[0]
	for i := 0; i+len(lower) <= len(s); i++ {
		if toLowerASCII(s[i]) != first {
			continue
		}
		j := 1
		for j < len(lower) && toLowerASCII(s[i+j]) == lower[j] {
			j++
		}
		if j == len(lower) {
			return true
		}
	}
	return false
}

// toLowerASCII lowers an ASCII upper-case letter and leaves any other byte.
func toLowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
