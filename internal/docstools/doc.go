// Package docstools holds the logic of the two document tools, search_docs
// and get_doc, in two forms: Tools for the public /mcp endpoint and Filtered
// for the investigator.
//
// Tools is the public form (ADR 0002 §12, ADR 0014 decision 7): the inputs
// and their range checks, the part rule that decides where a get_doc answer
// ends, the plain-text answers and their size bound, and the fixed texts a
// person can act on. It works against the document library through the small
// Docs port, which *knowledge.Service satisfies.
//
// Its results are not passed through the secret filter (ADR 0014 decision 7,
// clarifying ADR 0003 §5, which covers the investigator's runs): a person
// reads through Claude what they can already read on the Knowledge screen.
//
// Filtered is the investigator's form (ADR 0021 decisions 11 to 13). It
// takes the same inputs and gives the same fixed texts, and answers one JSON
// document whose text, names and titles passed the secret filter. Document
// text is filtered together with up to 64 KiB on each side and then cut, so
// the edge of a part or of an excerpt does not split a secret the filter
// sees there. Names and titles are filtered on their own. Known limit: the
// title of the section open at a part's start and the section title of a hit
// are shown even when their heading lies in a match of the text
// (TestFilteredOpenSection). Filtered is a type of its own, not a mode of
// Tools, so an unfiltered tool cannot be given to the investigator.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), and no MCP SDK (ADR 0014
// decisions 1 and 10). The SDK server and the /mcp middleware live in
// internal/docstools/adapters/mcpsdk.
package docstools

// Limits of the tools (ADR 0014 decision 7).
const (
	// PartMax is the most bytes of document text one get_doc answer
	// holds.
	PartMax = 24000
	// PartFloor is how far into a part, in bytes, a section start or a
	// page end must lie before get_doc ends the part there.
	PartFloor = 4000
	// LimitMax is the most hits search_docs returns.
	LimitMax = 20
	// LimitDefault is the number of hits search_docs returns when no limit
	// is given.
	LimitDefault = 10
	// ResultMaxChars is the most characters (runes) of a result's text,
	// the limit of ADR 0003 §3 and ADR 0010 §7.
	ResultMaxChars = 32000
	// HitSectionMax is the most characters of a search hit's section
	// title; a longer one is cut and ends with "…".
	HitSectionMax = 300
	// HitSnippetMax is the most characters of a search hit's snippet; a
	// longer one is cut and ends with "…".
	HitSnippetMax = 600
)

// Tools runs search_docs and get_doc against the document library (ADR
// 0014 decision 7). It is safe for concurrent use when its Docs is.
type Tools struct {
	docs Docs
}

// New returns the tools over d. The tools hold no logger and write no log
// line: they return internal errors, and the MCP handler logs each one
// once, without arguments (ADR 0014 decision 7).
func New(d Docs) *Tools {
	return &Tools{docs: d}
}
