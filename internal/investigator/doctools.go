package investigator

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
)

// maskedNote ends the description of every tool whose answer is filtered, the
// document tools and the New Relic tools, so Claude takes a marker for what
// it is and not for text of the source.
const maskedNote = " Secrets in the answer are masked: a [REDACTED:…] marker stands where one was."

// The input schemas of the document tools, with the inputs of ADR 0014
// decision 7. searchDocsArgs and getDocArgs decode them.
const (
	searchDocsSchema = `{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "the words to search for; only the first 500 bytes are used"
    },
    "limit": {
      "type": "integer", "minimum": 1, "maximum": 20,
      "description": "the most hits to return, 1 to 20; 10 when left out"
    }
  },
  "required": ["query"],
  "additionalProperties": false
}`
	getDocSchema = `{
  "type": "object",
  "properties": {
    "doc": {
      "type": "integer",
      "description": "the document's number, the N of doc N"
    },
    "page": {
      "type": "integer", "minimum": 1,
      "description": "the page to start at, from a search hit or the previous part; the first page when left out"
    },
    "offset": {
      "type": "integer", "minimum": 0,
      "description": "the byte offset in that page to start at, from a search hit or the previous part; 0 when left out"
    }
  },
  "required": ["doc"],
  "additionalProperties": false
}`
)

// searchDocsArgs are the arguments of search_docs.
type searchDocsArgs struct {
	Query string `json:"query"`
	Limit *int   `json:"limit"`
}

// getDocArgs are the arguments of get_doc.
type getDocArgs struct {
	Doc    int64 `json:"doc"`
	Page   *int  `json:"page"`
	Offset *int  `json:"offset"`
}

// DocumentTools returns the investigator's search_docs and get_doc over d
// (ADR 0021 decisions 11 to 13). Each answers the JSON document d gives.
// What docstools says to a person is a *UserError, with the same text; every
// other error is passed on, so a failure of the secret filter in d still
// drops the result (decision 3).
func DocumentTools(d *docstools.Filtered) []Tool {
	return []Tool{
		{
			Name:  "search_docs",
			Title: "Search documents",
			Description: "Search the documents of the Ops Copilot knowledge library. Each hit names the " +
				"document (doc N), its page and section, a snippet, and the page and offset to pass to " +
				"get_doc to read from where it matched." + maskedNote,
			InputSchema: json.RawMessage(searchDocsSchema),
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args searchDocsArgs
				if err := DecodeArgs(raw, &args, "query"); err != nil {
					return Result{}, err
				}
				return docResult(d.SearchDocs(ctx, docstools.SearchInput{Query: args.Query, Limit: args.Limit}))
			},
		},
		{
			Name:  "get_doc",
			Title: "Read a document",
			Description: "Read one part of a document's text, at most 24,000 bytes, from its start or " +
				"from a page and offset. The answer names the pages and sections it covers and, when " +
				"more text follows, the page and offset to pass to read the next part." + maskedNote,
			InputSchema: json.RawMessage(getDocSchema),
			Call: func(ctx context.Context, _ RunInfo, raw json.RawMessage) (Result, error) {
				var args getDocArgs
				if err := DecodeArgs(raw, &args, "doc"); err != nil {
					return Result{}, err
				}
				return docResult(d.GetDoc(ctx, docstools.GetDocInput{Doc: args.Doc, Page: args.Page, Offset: args.Offset}))
			},
		},
	}
}

// docResult turns what docstools.Filtered answers into what a tool answers.
func docResult(raw json.RawMessage, err error) (Result, error) {
	var userErr *docstools.UserError
	switch {
	case err == nil:
		return JSONResult(raw), nil
	case filterFailed(err): // first, so it also wins over a *UserError beside it
		return Result{}, err
	case errors.As(err, &userErr):
		return Result{}, &UserError{Text: userErr.Text}
	default:
		return Result{}, err
	}
}
