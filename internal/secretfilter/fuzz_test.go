package secretfilter_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// planted is the fixed known-format secret the fuzz targets plant between
// blanks in fuzzed text. plantedTail is long enough that fuzzed text
// without it cannot hold the secret, so a match in the output is the
// planted one.
var (
	planted     = awsKey
	plantedTail = awsKey[4:]
)

var fuzzSeeds = []string{
	"",
	"password=hunter2",
	`{"password":"hunter2","id":12345678901234567890}`,
	`[{"entity":{"guid":"` + b64URLSample + `"}},"` + sha1Empty + `"]`,
	`{"` + ghClassic + `":{"token":[1,2]}}`,
	"Authorization: Bearer abc\r\nCookie: a=b; sid=x",
	`password=\"p;w\"`,
	pemBegin + "\nRVhB",
	"https://u:pw@h/?token=x",
	`{"a":"\u00e9\ud800"}`,
	"[[[[",
	"{} {}",
	// Inputs whose first pass once left text a second pass changed.
	"sig=" + jwtSample,
	"https://" + ghClassic + "@h/x",
	"https://" + awsKey + "-x@h/x",
	"Bearer %20x",
	// Values that run on past a line end or an interior '='.
	"secret: \"a\nb\" x",
	`Authorization: Bearer token="abc123"`,
	"Bearer abc=def123",
	// Re-review rows (ADR 0013 §5 and §7) and the key forms of ADR 0013 §5.
	`hdr="Bearer dGVzdA==" token="xyz123"`,
	"mysql://u:[REDACTED:secret]hunter2@h/db",
	"A://u:!" + awsDocSample + "@h",
	"Bearer abc=Bearer %3A",
	`'password' => 'x', user[password]=y, {"DB Password":1,"pin":2}`,
	"/reset/" + hex32,
	// The connection-string class doc.go names, so every run checks its
	// exemption.
	`password="Digest \"";`,
	`password=" \"key'x""'";`,
	"Server=h;Password=\"a\nb\"\"c\nd\"\"S3CRET\";",
	`{"cs":"password=\"Digest \\\"\";","x":"Server=h;Password=\"a\nb\"\"c\nd\"\"S3CRET\";"}`,
}

// FuzzText checks that Text never panics, answers an error only over
// MaxInput, gives output that a second pass leaves as it is (but for the
// two classes doc.go names, see checkTextSecondPass), and never lets a planted
// known-format secret through.
func FuzzText(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s, false)
	}
	f.Fuzz(func(t *testing.T, s string, tool bool) {
		o := secretfilter.Options{ToolOutput: tool}
		got, err := secretfilter.Text(s, o)
		switch {
		case len(s) > secretfilter.MaxInput:
			if !errors.Is(err, secretfilter.ErrInput) || got != "" {
				t.Fatalf("Text over MaxInput = %d bytes, %v; want no output and ErrInput", len(got), err)
			}
			return
		case err != nil:
			t.Fatalf("Text: %v", err)
		}
		if len(got) <= secretfilter.MaxInput {
			checkTextSecondPass(t, s, o)
		}
		if strings.Contains(s, plantedTail) {
			return
		}
		got, err = secretfilter.Text(s+" "+planted+" "+s, o)
		if err != nil {
			t.Fatalf("Text (planted): %v", err)
		}
		if strings.Contains(got, plantedTail) {
			t.Fatalf("the planted secret survived: %q", got)
		}
	})
}

// FuzzView checks that Filter never panics, that the slice of the whole text
// is what Text gives, and that two slices that meet at any character
// boundary show each match on it as its whole marker and no piece of one
// (ADR 0021 §9, see checkCut), and that Slice and Masked agree on every
// character (checkCharacters).
func FuzzView(f *testing.F) {
	for i, s := range fuzzSeeds {
		f.Add(s, len(s)/2, i%2 == 0)
	}
	f.Add("a password=hunter2 b", 14, true)
	f.Add("Cookie: a=b; auth="+jwtSample+"; sid=x", 30, true)
	f.Add("mật khẩu password=mưa密碼 x", 25, false)
	f.Fuzz(func(t *testing.T, s string, c int, tool bool) {
		if !utf8.ValidString(s) || len(s) > secretfilter.MaxInput {
			return
		}
		o := secretfilter.Options{ToolOutput: tool}
		v := mustFilter(t, s, o)
		full := mustTextOpts(t, s, o)
		if got := mustSlice(t, v, 0, len(s)); got != full {
			t.Fatalf("Slice of the whole of %q = %q, want %q", s, got, full)
		}
		checkCut(t, v, s, full, 0, boundary(s, c), len(s))
		checkCharacters(t, v, s)
	})
}

// FuzzJSON checks that JSON never panics, gives valid JSON for valid JSON,
// which a second pass leaves as it is (but for the two classes doc.go names),
// ErrInput for input json.Valid
// rejects and no output with an error, and never lets a planted
// known-format secret through, in a key, a value or an identifier value.
func FuzzJSON(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add([]byte(s), false)
	}
	f.Fuzz(func(t *testing.T, raw []byte, tool bool) {
		o := secretfilter.Options{ToolOutput: tool, Identifiers: []string{"id", "a.b"}}
		got, err := secretfilter.JSON(raw, o)
		switch {
		case err != nil && got != nil:
			t.Fatalf("JSON returned output with %v", err)
		case errors.Is(err, secretfilter.ErrInternal):
			t.Fatalf("JSON: %v", err)
		case json.Valid(raw) && len(raw) <= secretfilter.MaxInput && err != nil:
			t.Fatalf("JSON refused valid JSON: %v", err)
		case json.Valid(raw) && !json.Valid(got):
			t.Fatalf("JSON gave invalid JSON %q", got)
		case !json.Valid(raw) && !errors.Is(err, secretfilter.ErrInput):
			t.Fatalf("JSON on input json.Valid rejects: error = %v, want ErrInput", err)
		}
		if err == nil && len(got) <= secretfilter.MaxInput {
			checkJSONSecondPass(t, raw, o)
		}

		s := string(raw)
		if strings.Contains(s, plantedTail) {
			return
		}
		text := s + " " + planted + " " + s
		doc := map[string]any{
			text: text,
			"id": text,
			"a":  map[string]any{"b": []string{text}},
		}
		in, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if len(in) > secretfilter.MaxInput {
			return
		}
		got, err = secretfilter.JSON(in, o)
		if err != nil {
			t.Fatalf("JSON (planted): %v", err)
		}
		if strings.Contains(string(got), plantedTail) {
			t.Fatalf("the planted secret survived: %q", got)
		}
		// The masked key is still one JSON string: the document keeps its
		// three keys (ADR 0013 §6).
		var back map[string]json.RawMessage
		if err := json.Unmarshal(got, &back); err != nil || len(back) != len(doc) {
			t.Fatalf("JSON (planted) = %q: %d keys, %v; want %d keys", got, len(back), err, len(doc))
		}
	})
}
