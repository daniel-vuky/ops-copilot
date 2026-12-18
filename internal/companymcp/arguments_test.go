package companymcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// projectRepos are the repositories of the project in these tests.
var projectRepos = []string{"acme/shop", "acme/shop-api"}

// checkSchema is the tool of these tests.
const checkSchema = `{"type":"object","properties":{"repo":{"type":"string"},"path":{"type":"string"},` +
	`"lines":{"type":"array"},"filter":{"type":"object"},"size":{"type":"number"}}}`

// refusedArguments never leave. Each is refused with a text of its own.
var refusedArguments = []struct{ name, args, text string }{
	{"other case", `{"repo":"Acme/Shop"}`, textRepository},
	{"trailing slash", `{"repo":"acme/shop/"}`, textRepository},
	{"leading slash", `{"repo":"/acme/shop"}`, textRepository},
	{"blank before", `{"repo":" acme/shop"}`, textRepository},
	{"blank after", `{"repo":"acme/shop "}`, textRepository},
	{"line end after", `{"repo":"acme/shop\n"}`, textRepository},
	{"zero byte after", `{"repo":"acme/shop\u0000"}`, textRepository},
	{"prefix of an allowed one", `{"repo":"acme/sho"}`, textRepository},
	{"suffix of an allowed one", `{"repo":"shop"}`, textRepository},
	{"more than an allowed one", `{"repo":"acme/shop-web"}`, textRepository},
	{"path out of an allowed one", `{"repo":"acme/shop/../secret"}`, textRepository},
	{"percent escape", `{"repo":"acme%2Fshop"}`, textRepository},
	{"two in one", `{"repo":"acme/shop,acme/shop-api"}`, textRepository},
	{"look-alike letter", `{"repo":"\u0430cme/shop"}`, textRepository},
	{"another repository", `{"repo":"acme/secret"}`, textRepository},
	{"empty", `{"repo":""}`, textRepository},
	{"null", `{"repo":null}`, textRepository},
	{"number", `{"repo":1}`, textRepository},
	{"boolean", `{"repo":true}`, textRepository},
	{"list", `{"repo":["acme/shop"]}`, textRepository},
	{"object", `{"repo":{"repo":"acme/shop"}}`, textRepository},
	{"missing", `{"path":"a.go"}`, textRepository},
	{"no members", `{}`, textRepository},
	{"only in a nested object", `{"filter":{"repo":"acme/shop"}}`, textRepository},

	{"twice", `{"repo":"acme/shop","repo":"acme/secret"}`, textObject},
	{"twice the same", `{"repo":"acme/shop","repo":"acme/shop"}`, textObject},
	{"twice, one escaped", `{"repo":"acme/shop","\u0072epo":"acme/secret"}`, textObject},
	{"twice deep down", `{"repo":"acme/shop","filter":{"a":[{"b":1,"b":2}]}}`, textObject},
	{"invalid UTF-8 in a value", "{\"repo\":\"acme/shop\",\"path\":\"\xff\"}", textObject},
	{"invalid UTF-8 in a name", "{\"repo\":\"acme/shop\",\"\xff\":1}", textObject},
	{"half a surrogate pair", `{"repo":"acme/shop","path":"\ud800"}`, textObject},
	{"trailing object", `{"repo":"acme/shop"}{"repo":"acme/secret"}`, textObject},
	{"trailing bracket", `{"repo":"acme/shop"}}`, textObject},
	{"broken", `{"repo":"acme/shop"`, textObject},
	{"comment", `{"repo":"acme/shop"/**/}`, textObject},
	{"byte order mark", "\ufeff" + `{"repo":"acme/shop"}`, textObject},
	{"array", `[{"repo":"acme/shop"}]`, textObject},
	{"string", `"acme/shop"`, textObject},
	{"null document", `null`, textObject},
	{"nothing", ``, textObject},
	{"white space", " \n", textObject},

	{"another case beside it", `{"repo":"acme/shop","Repo":"acme/secret"}`, textUndeclared},
	{"another case alone", `{"REPO":"acme/shop"}`, textUndeclared},
	{"blank in the name", `{"repo":"acme/shop","repo ":"acme/secret"}`, textUndeclared},
	{"undeclared", `{"repo":"acme/shop","branch":"main"}`, textUndeclared},
	{"empty name", `{"repo":"acme/shop","":1}`, textUndeclared},
	{"meta", `{"repo":"acme/shop","_meta":{"progressToken":1}}`, textUndeclared},
	{"offset in another case", `{"repo":"acme/shop","Result_Offset":1}`, textUndeclared},

	{"negative offset", `{"repo":"acme/shop","result_offset":-1}`, textOffset},
	{"offset as minus zero", `{"repo":"acme/shop","result_offset":-0}`, textOffset},
	{"offset with a fraction", `{"repo":"acme/shop","result_offset":1.5}`, textOffset},
	{"offset as a string", `{"repo":"acme/shop","result_offset":"1"}`, textOffset},
	{"offset as null", `{"repo":"acme/shop","result_offset":null}`, textOffset},
	{"offset as a list", `{"repo":"acme/shop","result_offset":[1]}`, textOffset},
	{"offset over the limit", `{"repo":"acme/shop","result_offset":2147483648}`, textOffset},
	{"offset far over the limit", `{"repo":"acme/shop","result_offset":1e999999999}`, textOffset},
}

// acceptedArguments leave as want, with offset read from them.
var acceptedArguments = []struct {
	name, args, want string
	offset           int
}{
	{"repository", `{"repo":"acme/shop"}`, `{"repo":"acme/shop"}`, 0},
	{"the other repository", `{"repo":"acme/shop-api"}`, `{"repo":"acme/shop-api"}`, 0},
	{"escaped member name", `{"\u0072epo":"acme/shop"}`, `{"repo":"acme/shop"}`, 0},
	{"escaped value", `{"repo":"acme\/sh\u006fp"}`, `{"repo":"acme/shop"}`, 0},
	{"white space", " { \"repo\" : \"acme/shop\" } \n", `{"repo":"acme/shop"}`, 0},
	{"offset", `{"result_offset":30000,"repo":"acme/shop"}`, `{"repo":"acme/shop"}`, 30000},
	{"offset 0", `{"repo":"acme/shop","result_offset":0}`, `{"repo":"acme/shop"}`, 0},
	{"largest offset", `{"repo":"acme/shop","result_offset":2147483647}`, `{"repo":"acme/shop"}`, 2147483647},
	{"escaped offset name", `{"repo":"acme/shop","result\u005foffset":7}`, `{"repo":"acme/shop"}`, 7},
	{
		"numbers keep their text",
		`{"size":1e2,"lines":[12345678901234567890,1.10,-0,1E+400],"repo":"acme/shop"}`,
		`{"lines":[12345678901234567890,1.10,-0,1E+400],"repo":"acme/shop","size":1e2}`, 0,
	},
	{
		"other values",
		`{"repo":"acme/shop","path":"a<b>&\"c\" é 😀","filter":{"repo":"x","result_offset":1,"n":null,"t":true,"e":{}},"lines":[]}`,
		`{"filter":{"e":{},"n":null,"repo":"x","result_offset":1,"t":true},"lines":[],"path":"a<b>&\"c\" é 😀","repo":"acme/shop"}`, 0,
	},
}

func TestCheckRefuses(t *testing.T) {
	f := mustFit(t, checkSchema)
	for _, tt := range refusedArguments {
		t.Run(tt.name, func(t *testing.T) {
			got, err := check(f, "repo", projectRepos, json.RawMessage(tt.args))
			wantRefusal(t, got, err, tt.text)
		})
	}
}

// wantRefusal checks that a call is refused with the fixed text alone.
func wantRefusal(t *testing.T, got checkedCall, err error, text string) {
	t.Helper()
	var ue *UserError
	if !errors.As(err, &ue) || ue.Text != text {
		t.Errorf("check() error = %v, want %q", err, text)
	}
	if got.args != nil || got.offset != 0 {
		t.Errorf("check() = %s, %d beside its error", got.args, got.offset)
	}
}

func TestCheckAccepts(t *testing.T) {
	f := mustFit(t, checkSchema)
	for _, tt := range acceptedArguments {
		t.Run(tt.name, func(t *testing.T) {
			got, err := check(f, "repo", projectRepos, json.RawMessage(tt.args))
			if err != nil {
				t.Fatalf("check() error = %v", err)
			}
			if string(got.args) != tt.want || got.offset != tt.offset {
				t.Errorf("check() = %s, %d, want %s, %d", got.args, got.offset, tt.want, tt.offset)
			}
		})
	}
}

func TestCheckSize(t *testing.T) {
	f := mustFit(t, checkSchema)
	sized := func(n int) json.RawMessage {
		const head, tail = `{"repo":"acme/shop","path":"`, `"}`
		return json.RawMessage(head + strings.Repeat("a", n-len(head)-len(tail)) + tail)
	}
	if _, err := check(f, "repo", projectRepos, sized(64<<10)); err != nil {
		t.Errorf("check() of 64 KiB error = %v", err)
	}
	got, err := check(f, "repo", projectRepos, sized(64<<10+1))
	wantRefusal(t, got, err, textArgsLarge)
}

// TestCheckSecondSpelling covers a company tool that itself has a second
// spelling of the repository argument: what it holds is not checked, so a call
// that gives it does not leave.
func TestCheckSecondSpelling(t *testing.T) {
	f, reason, _ := fitOne(t, readFile(`{"type":"object","properties":{"repo":{"type":"string"},"Repo":{"type":"string"}}}`))
	if reason != "" {
		t.Fatalf("fit() reason = %q", reason)
	}
	for _, args := range []string{
		`{"repo":"acme/shop","Repo":"acme/secret"}`,
		`{"repo":"acme/shop","Repo":"acme/shop"}`,
		`{"Repo":"acme/shop"}`,
	} {
		got, err := check(f, "repo", projectRepos, json.RawMessage(args))
		wantRefusal(t, got, err, textSpelling)
	}
	if _, err := check(f, "repo", projectRepos, json.RawMessage(`{"repo":"acme/shop"}`)); err != nil {
		t.Errorf("check() without it error = %v", err)
	}
}

func TestCheckWithoutRepositories(t *testing.T) {
	for _, args := range []string{`{"repo":"acme/shop"}`, `{"repo":""}`, `{}`} {
		got, err := check(mustFit(t, checkSchema), "repo", nil, json.RawMessage(args))
		wantRefusal(t, got, err, textRepository)
	}
}

// FuzzCheck checks that no arguments panic, that a refusal is a *UserError
// alone, and that what leaves names one of the project's repositories under
// every reading of its members, with nothing else changed.
func FuzzCheck(f *testing.F) {
	for _, tt := range refusedArguments {
		f.Add([]byte(tt.args))
	}
	for _, tt := range acceptedArguments {
		f.Add([]byte(tt.args))
	}
	tool := mustFit(f, checkSchema)
	f.Fuzz(func(t *testing.T, raw []byte) {
		got, err := check(tool, "repo", projectRepos, raw)
		if err != nil {
			var ue *UserError
			if !errors.As(err, &ue) || got.args != nil || got.offset != 0 {
				t.Fatalf("check(%q) = %+v, %v, want a *UserError alone", raw, got, err)
			}
			return
		}
		sent := decodeNumbers(t, got.args)
		repo, ok := sent["repo"].(string)
		if !ok || !slices.Contains(projectRepos, repo) {
			t.Fatalf("check(%q) = %s, which names no repository of the project", raw, got.args)
		}
		for name := range sent {
			if name != "repo" && strings.EqualFold(name, "repo") || name == OffsetArg {
				t.Fatalf("check(%q) = %s, which holds %q", raw, got.args, name)
			}
		}
		// encoding/json takes a member in any letter case for a field.
		var loose struct{ Repo string }
		if err := json.Unmarshal(got.args, &loose); err != nil || loose.Repo != repo {
			t.Fatalf("check(%q) = %s, read as %q, %v", raw, got.args, loose.Repo, err)
		}
		want := decodeNumbers(t, raw)
		delete(want, OffsetArg)
		if !reflect.DeepEqual(sent, want) {
			t.Fatalf("check(%q) = %s, which holds other values", raw, got.args)
		}
		again, err := check(tool, "repo", projectRepos, got.args)
		if err != nil || !bytes.Equal(again.args, got.args) || again.offset != 0 {
			t.Fatalf("check(%s), checked again, = %+v, %v", got.args, again, err)
		}
	})
}

// decodeNumbers decodes an object with its numbers as their text.
func decodeNumbers(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return v
}
