package nrtools

import (
	"errors"
	"strings"
	"testing"
)

// keptQueries are sent as they are.
var keptQueries = []struct{ name, query string }{
	{"limit", "SELECT * FROM Log LIMIT 5"},
	{"lower case", "select * from Log limit 5"},
	{"mixed case", "SeLeCt * FROM Log LiMiT 5"},
	{"limit max", "FROM Log SELECT count(*) LIMIT MAX SINCE 1 day ago"},
	{"show", "SHOW EVENT TYPES SINCE 1 day ago"},
	{"lower case show", "show event types"},
	{"leading line comment", "-- errors first\nSELECT * FROM Log LIMIT 5"},
	{"leading block comment", "/* errors first */ SELECT * FROM Log LIMIT 5"},
	{"leading white space", " \t\r\nSELECT * FROM Log LIMIT 5"},
	{"word right after a comment", "/**/SELECT/**/1 LIMIT/**/5"},
	{"limit after a subquery", "SELECT * FROM (FROM Log SELECT * LIMIT 1) LIMIT 5"},
	{"limit on the line after a comment", "SELECT * FROM Log -- note\nLIMIT 5"},
	{"a carriage return ends a line comment", "SELECT * FROM Log -- note\rLIMIT 5"},
}

// limitedQueries get a LIMIT line.
var limitedQueries = []struct{ name, query string }{
	{"no limit", "SELECT * FROM Log"},
	{"from first", "FROM Log SELECT count(*)"},
	{"with first", "WITH aparse(message, '% took *ms') AS ms SELECT ms FROM Log"},
	{"ends in a line end", "SELECT * FROM Log\n"},
	{"ends in a dash comment", "SELECT * FROM Log -- note"},
	{"ends in a slash comment", "SELECT * FROM Log // note"},
	{"limit in a subquery", "SELECT * FROM (FROM Log SELECT * LIMIT 5)"},
	{"limit in square brackets", "SELECT x[limit] FROM Log"},
	{"limit in curly brackets", "SELECT {limit} FROM Log"},
	{"limit in single quotes", "SELECT * FROM Log WHERE message = 'LIMIT 5'"},
	{"limit in double quotes", `SELECT * FROM Log WHERE message = "LIMIT 5"`},
	{"limit in a backtick name", "SELECT `limit` FROM Log"},
	{"limit in a block comment", "SELECT * FROM Log /* LIMIT 5 */"},
	{"limit in a dash comment", "SELECT * FROM Log -- LIMIT 5"},
	{"limit in a slash comment", "SELECT * FROM Log // LIMIT 5"},
	{"dotted limit", "SELECT rate.limit FROM X"},
	{"limit in a longer word", "SELECT limits, _limit, limit_5, \u00e9limit FROM X"},
	{"delete in single quotes", "SELECT * FROM Span WHERE name = 'DELETE'"},
	{"delete in double quotes", `SELECT * FROM Span WHERE name = "DELETE"`},
	{"delete in a backtick name", "SELECT `delete` FROM Span"},
	{"delete in comments", "SELECT 1 /* DELETE */ -- DELETE\n // DELETE"},
	{"dotted delete", "SELECT http.delete FROM Span"},
	{"delete in a longer word", "SELECT deleted, delete_at, delete\u00e9 FROM Span"},
	{"semicolon in a string", "SELECT * FROM Log WHERE message = ';'"},
	{"semicolon in a block comment", "SELECT 1 /* ; */"},
	{"semicolon in a line comment", "SELECT 1 -- ;"},
	{"escaped quote", `SELECT * FROM Log WHERE message = 'it\'s; DELETE'`},
	{"escaped double quote", `SELECT * FROM Log WHERE message = "a\"; DELETE"`},
	{"escaped backslash ends the string", `SELECT * FROM Log WHERE message = 'a\\' AND b = ';'`},
	{"doubled quote", "SELECT * FROM Log WHERE message = 'it''s; DELETE'"},
	{"other quotes in a string", "SELECT * FROM Log WHERE message = 'a \" ` b'"},
	{"comment marks in a string", "SELECT * FROM Log WHERE message = '/* -- //'"},
	{"quote in a comment", "SELECT 1 -- it's\n"},
	{"brackets in strings and comments", "SELECT '(' /* [ */ -- {"},
	{"nested brackets", "SELECT f([1, {a: (2)}]) FROM Log"},
	{"single comment characters", "SELECT a - b / c * d FROM Log"},
	{"other scripts", "SELECT * FROM Log WHERE t\u00ean = 'l\u1ed7i' \u2014 \u00a0"},
	{"replacement character", "SELECT * FROM Log WHERE message = '\ufffd'"},
	{"tab, line feed and carriage return", "SELECT\t1,\r\n'\t\r\n' /* \t\r\n */"},
	{"longest", padQuery("SELECT * FROM Log WHERE message = 'x", "'", maxQueryBytes)},
}

// refusedQueries are refused with the text of the rule they break.
var refusedQueries = []struct{ name, query, want string }{
	{"empty", "", textQueryStart},
	{"blank", " \t\r\n", textQueryStart},
	{"line comment only", "-- SELECT 1", textQueryStart},
	{"block comment only", "/* SELECT 1 */", textQueryStart},
	{"graphql", "{ actor { user { name } } }", textQueryStart},
	{"graphql query", "query { actor }", textQueryStart},
	{"graphql mutation", "mutation { x }", textQueryStart},
	{"bracket first", "(SELECT 1)", textQueryStart},
	{"string first", "'SELECT' 1", textQueryStart},
	{"backtick name first", "`SELECT` 1", textQueryStart},
	{"longer word first", "SELECTED 1", textQueryStart},
	{"dotted word first", "SELECT.x 1", textQueryStart},
	{"long s in select", "\u017fELECT 1", textQueryStart},
	{"long s in show", "\u017fHOW EVENT TYPES", textQueryStart},
	{"no-break space first", "\u00a0SELECT 1", textQueryStart},
	{"byte order mark first", "\ufeffSELECT 1", textQueryStart},

	{"delete first", "DELETE FROM Span", textQueryDelete},
	{"lower case delete last", "FROM Span delete", textQueryDelete},
	{"delete after a comment", "FROM Span/**/DELETE", textQueryDelete},
	{"delete after a line comment", "FROM Span -- note\nDELETE", textQueryDelete},
	{"delete after a carriage return", "FROM Span -- note\rDELETE", textQueryDelete},
	{"delete in brackets", "SELECT * FROM (FROM Span DELETE)", textQueryDelete},
	{"delete after an escaped backslash", `SELECT 'a\\' DELETE`, textQueryDelete},
	{"delete after a backtick name with a backslash", "SELECT `a\\` DELETE", textQueryDelete},
	{"delete before a combining mark", "FROM Span DELETE\u0301", textQueryDelete},

	{"semicolon last", "SELECT 1;", textQuerySemicolon},
	{"second statement", "SELECT 1; SELECT 2", textQuerySemicolon},
	{"semicolon in brackets", "SELECT (1;2)", textQuerySemicolon},

	{"unclosed single quote", "SELECT 'a", textQueryUnclosed},
	{"unclosed double quote", `SELECT "a`, textQueryUnclosed},
	{"unclosed backtick", "SELECT `a", textQueryUnclosed},
	{"unclosed comment", "SELECT 1 /* a", textQueryUnclosed},
	{"comment opened and half closed", "SELECT 1 /*/", textQueryUnclosed},
	{"string closed by an escaped quote", `SELECT 'a\'`, textQueryUnclosed},
	{"string ending in a backslash", `SELECT 'a\`, textQueryUnclosed},
	{"string closed by the other quote", `SELECT 'a"`, textQueryUnclosed},

	{"unclosed round bracket", "SELECT (1", textQueryBrackets},
	{"unclosed square bracket", "SELECT [1", textQueryBrackets},
	{"unclosed curly bracket", "SELECT {1", textQueryBrackets},
	{"wrong kind", "SELECT (]", textQueryBrackets},
	{"crossed", "SELECT ([)]", textQueryBrackets},
	{"closed and never opened", "SELECT )", textQueryBrackets},
	{"bracket closed in a comment", "SELECT (1 -- )", textQueryBrackets},

	{"nul", "SELECT 1\x00", textQueryCharacter},
	{"nul first", "\x00SELECT 1", textQueryCharacter},
	{"nul in a word", "SELECT a\x00b", textQueryCharacter},
	{"vertical tab", "SELECT\v1", textQueryCharacter},
	{"delete character", "SELECT 1\x7f", textQueryCharacter},
	{"next line", "SELECT\u00851", textQueryCharacter},
	{"nul in a string", "SELECT 'a\x00'", textQueryCharacter},
	{"escaped nul in a string", "SELECT 'a\\\x00'", textQueryCharacter},
	{"vertical tab in a backtick name", "SELECT `a\v`", textQueryCharacter},
	{"next line in a string", "SELECT 'a\u0085'", textQueryCharacter},
	{"nul in a line comment", "SELECT 1 -- \x00", textQueryCharacter},
	{"vertical tab in a block comment", "SELECT 1 /* \v */", textQueryCharacter},
	{"next line in a line comment", "SELECT 1 // \u0085", textQueryCharacter},
	{"invalid utf-8", "SELECT \xff", textQueryCharacter},
	{"invalid utf-8 in a string", "SELECT '\xc3'", textQueryCharacter},
	{"invalid utf-8 in a comment", "SELECT 1 -- \xc3", textQueryCharacter},
	{"invalid utf-8 in a word", "SELECT a\xe1\xbb", textQueryCharacter},

	{"too long", padQuery("SELECT * FROM Log WHERE message = 'x", "'", maxQueryBytes+1), textQueryLong},
	{"too long with a limit", padQuery("SELECT '", "' LIMIT 5", maxQueryBytes+1), textQueryLong},
}

// padQuery returns head, as many x as make the query size bytes long, and tail.
func padQuery(head, tail string, size int) string {
	return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
}

func TestPrepareNRQLKept(t *testing.T) {
	for _, tt := range keptQueries {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepareNRQL(tt.query)
			if err != nil {
				t.Fatalf("prepareNRQL(%q) error = %v", tt.query, err)
			}
			if got.text != tt.query || got.limitAdded {
				t.Errorf("prepareNRQL(%q) = %+v, want the query unchanged", tt.query, got)
			}
		})
	}
}

func TestPrepareNRQLLimitAdded(t *testing.T) {
	for _, tt := range limitedQueries {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepareNRQL(tt.query)
			if err != nil {
				t.Fatalf("prepareNRQL(%q) error = %v", tt.query, err)
			}
			if want := tt.query + "\nLIMIT 100"; got.text != want || !got.limitAdded {
				t.Errorf("prepareNRQL(%q) = %+v, want text %q and limitAdded", tt.query, got, want)
			}
		})
	}
}

func TestPrepareNRQLRefused(t *testing.T) {
	for _, tt := range refusedQueries {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prepareNRQL(tt.query)
			checkRefused(t, tt.query, got, err, tt.want)
		})
	}
}

// checkRefused fails the test unless err is a *UserError with the text want
// and got is empty.
func checkRefused(t *testing.T, query string, got prepared, err error, want string) {
	t.Helper()
	var ue *UserError
	if !errors.As(err, &ue) {
		t.Fatalf("prepareNRQL(%q) = %+v, %v, want a *UserError", query, got, err)
	}
	if ue.Text != want {
		t.Errorf("prepareNRQL(%q) text = %q, want %q", query, ue.Text, want)
	}
	if got != (prepared{}) {
		t.Errorf("prepareNRQL(%q) = %+v beside an error, want it empty", query, got)
	}
}

// TestPrepareNRQLRefusalHoldsNoQuery puts a marker next to what breaks each
// rule and looks for it in the text.
func TestPrepareNRQLRefusalHoldsNoQuery(t *testing.T) {
	const marker = "zebra"
	tests := []struct{ query, want string }{
		{"zebra", textQueryStart},
		{"zebra { zebra }", textQueryStart},
		{"FROM zebra DELETE zebra", textQueryDelete},
		{"SELECT zebra; zebra", textQuerySemicolon},
		{"SELECT 'zebra", textQueryUnclosed},
		{"SELECT `zebra", textQueryUnclosed},
		{"SELECT 1 /* zebra", textQueryUnclosed},
		{"SELECT (zebra", textQueryBrackets},
		{"SELECT (zebra]", textQueryBrackets},
		{"SELECT zebra\x00zebra", textQueryCharacter},
		{"SELECT zebra\xffzebra", textQueryCharacter},
		{"SELECT " + strings.Repeat(marker, maxQueryBytes), textQueryLong},
	}
	for _, tt := range tests {
		got, err := prepareNRQL(tt.query)
		checkRefused(t, tt.query, got, err, tt.want)
		if strings.Contains(err.Error(), marker) {
			t.Errorf("prepareNRQL(%q) error = %q, which repeats the query", tt.query, err)
		}
	}
}

func TestPrepareNRQLRenames(t *testing.T) {
	tests := []struct {
		query string
		want  bool
	}{
		{"SELECT password AS 'x' FROM Log", true},
		{"SELECT password as x FROM Log", true},
		{"SELECT password aS `x` FROM Log", true},
		{"SELECT password/**/AS/**/x FROM Log", true},
		{"WITH aparse(message, '*:*') AS (a, b) SELECT a FROM Log", true},
		{"SELECT * FROM (SELECT password AS x FROM Log)", true},
		{"SELECT password AS x FROM Log LIMIT 5", true},
		{"SELECT password FROM Log", false},
		{"SELECT 'AS' FROM Log", false},
		{`SELECT "AS" FROM Log`, false},
		{"SELECT `AS` FROM Log", false},
		{"SELECT x.as FROM Log", false},
		{"SELECT alias FROM Log", false},
		{"SELECT a /* AS x */ FROM Log", false},
		{"SELECT a -- AS x\nFROM Log", false},
		{"SELECT a // AS x\nFROM Log", false},
		{"SELECT a A\u017f b", false},
		{"SHOW EVENT TYPES", false},
	}
	for _, tt := range tests {
		got, err := prepareNRQL(tt.query)
		if err != nil {
			t.Errorf("prepareNRQL(%q) error = %v", tt.query, err)
			continue
		}
		if got.renames != tt.want {
			t.Errorf("prepareNRQL(%q) renames = %v, want %v", tt.query, got.renames, tt.want)
		}
	}
}

// FuzzPrepareNRQL checks that no query panics, that a refusal is a
// *UserError with no query beside it, that an accepted query is sent as it
// is or with the LIMIT line, and that preparing it again changes nothing.
func FuzzPrepareNRQL(f *testing.F) {
	for _, tt := range keptQueries {
		f.Add(tt.query)
	}
	for _, tt := range limitedQueries {
		f.Add(tt.query)
	}
	for _, tt := range refusedQueries {
		f.Add(tt.query)
	}
	f.Fuzz(func(t *testing.T, query string) {
		got, err := prepareNRQL(query)
		if err != nil {
			var ue *UserError
			if !errors.As(err, &ue) || got != (prepared{}) {
				t.Fatalf("prepareNRQL(%q) = %+v, %v, want a *UserError alone", query, got, err)
			}
			return
		}
		want := query
		if got.limitAdded {
			want += "\nLIMIT 100"
		}
		if got.text != want {
			t.Fatalf("prepareNRQL(%q) text = %q, want %q", query, got.text, want)
		}
		if len(got.text) > maxQueryBytes {
			return
		}
		again, err := prepareNRQL(got.text)
		if err != nil {
			t.Fatalf("prepareNRQL(%q), prepared again, error = %v", got.text, err)
		}
		if again.text != got.text || again.limitAdded || again.renames != got.renames {
			t.Fatalf("prepareNRQL(%q), prepared again, = %+v", got.text, again)
		}
	})
}
