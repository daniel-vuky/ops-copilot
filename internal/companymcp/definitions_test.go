package companymcp

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// repoSchema is the smallest fit input schema for the argument "repo".
const repoSchema = `{"type":"object","properties":{"repo":{"type":"string"}}}`

// madeUpToken returns a made-up token the filter masks. It is put together
// here so that the repository holds no token.
func madeUpToken() string {
	return "ghp" + "_" + strings.Repeat("a1B2c3D4", 5)[:36]
}

// readFile returns a read-only tool called read_file with the input schema.
func readFile(schema string) ServerTool {
	return ServerTool{
		Name: "read_file", Title: "Read a file", Description: "Reads one file.",
		InputSchema: json.RawMessage(schema), ReadOnly: true,
	}
}

// fitOne runs fit on one tool that is wanted and returns what it says of it.
func fitOne(t *testing.T, tool ServerTool) (f fitTool, reason, warning string) {
	t.Helper()
	tools, reasons, warnings := fit([]ServerTool{tool}, []string{tool.Name}, "repo")
	f, ok := tools[tool.Name]
	if reason = reasons[tool.Name]; ok != (reason == "") {
		t.Fatalf("fit() gave the tool: %v, with reason %q; want one of the two", ok, reason)
	}
	return f, reason, warnings[tool.Name]
}

// mustFit returns the fit tool of a schema that must be fit without a warning.
func mustFit(t testing.TB, schema string) fitTool {
	t.Helper()
	tools, reasons, warnings := fit([]ServerTool{readFile(schema)}, []string{"read_file"}, "repo")
	if len(tools) != 1 || len(reasons) != 0 || len(warnings) != 0 {
		t.Fatalf("fit(%s) = %v, %v, %v, want one tool", schema, tools, reasons, warnings)
	}
	return tools["read_file"]
}

// asJSON returns v as JSON, so that two values can be compared as text.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// nested returns a fit schema whose containers are depth levels deep, the
// schema itself being the first.
func nested(depth int) string {
	// The schema, properties, deep and its list are the first four.
	return `{"type":"object","properties":{"repo":{"type":"string"},"deep":{"x":` +
		strings.Repeat("[", depth-3) + strings.Repeat("]", depth-3) + `}}}`
}

// sized returns a fit schema of n bytes as compact JSON.
func sized(n int) string {
	const head, tail = `{"description":"`, `","properties":{"repo":{"type":"string"}},"type":"object"}`
	return head + strings.Repeat("a ", n)[:n-len(head)-len(tail)] + tail
}

func TestFitSchema(t *testing.T) {
	withTop := func(member string) string {
		return `{"type":"object",` + member + `,"properties":{"repo":{"type":"string"}}}`
	}
	withProperty := func(member string) string {
		return `{"type":"object","properties":{"repo":{"type":"string"},` + member + `}}`
	}
	secret := madeUpToken()
	tests := []struct {
		name, schema, reason string // reason is "" for a fit tool
	}{
		{"smallest", repoSchema, ""},
		{"no schema", ``, reasonNotObject},
		{"null", `null`, reasonNotObject},
		{"boolean", `true`, reasonNotObject},
		{"array", `[]`, reasonNotObject},
		{"broken", `{"type":"object"`, reasonNotObject},
		{"two values", repoSchema + `{}`, reasonNotObject},
		{"member twice", withTop(`"type":"object"`), reasonNotObject},
		{"member twice below the top level", withProperty(`"o":{"items":{"type":"string","type":"number"}}`), reasonNotObject},
		{"invalid UTF-8", withProperty("\"o\":{\"pattern\":\"\xff\"}"), reasonNotObject},
		{"no type", `{"properties":{"repo":{"type":"string"}}}`, reasonNotObject},
		{"other type", `{"type":"array","properties":{"repo":{"type":"string"}}}`, reasonNotObject},
		{"list of types", `{"type":["object"],"properties":{"repo":{"type":"string"}}}`, reasonNotObject},

		{"16 KiB", sized(16 << 10), ""},
		{"16 KiB and white space", strings.ReplaceAll(sized(16<<10), `,"type"`, ",\n\n  \"type\""), ""},
		{"16 KiB and one byte", sized(16<<10 + 1), reasonTooLarge},
		{"32 levels", nested(32), ""},
		{"33 levels", nested(33), reasonTooDeep},

		{"oneOf", withTop(`"oneOf":[{}]`), reasonChoice},
		{"anyOf", withTop(`"anyOf":[{}]`), reasonChoice},
		{"allOf", withTop(`"allOf":[{}]`), reasonChoice},
		{"not", withTop(`"not":{}`), reasonChoice},
		{"if", withTop(`"if":{}`), reasonChoice},
		{"$ref", withTop(`"$ref":"#/$defs/a"`), reasonChoice},
		{"patternProperties", withTop(`"patternProperties":{}`), reasonChoice},
		{"anyOf in a property", withProperty(`"ref":{"anyOf":[{"type":"string"},{"type":"null"}]}`), ""},
		{"property called not", withProperty(`"not":{"type":"string"}`), ""},

		{"name of 64", withProperty(`"` + strings.Repeat("a.", 32) + `":{}`), ""},
		{"name of 65", withProperty(`"` + strings.Repeat("a.", 32) + `a":{}`), reasonBadName},
		{"empty name", withProperty(`"":{}`), reasonBadName},
		{"name with a dollar", withProperty(`"$top":{}`), reasonBadName},
		{"name with another letter", withProperty(`"d\u00e9p\u00f4t":{}`), reasonBadName},
		{"bad name in a nested object", withProperty(`"o":{"type":"object","properties":{"a b":{}}}`), reasonBadName},
		{"bad name in a list item", withProperty(`"o":{"items":{"anyOf":[{"properties":{"a b":{}}}]}}`), reasonBadName},
		{"bad name in a definition", withTop(`"$defs":{"o":{"properties":{"a b":{}}}}`), reasonBadName},
		{"bad name under an unknown keyword", withTop(`"x-o":{"properties":{"a b":{}}}`), reasonBadName},
		{"other characters outside properties", withTop(`"$defs":{"a b":{}}`), ""},
		{"property called properties", withProperty(`"properties":{"$comment":"a list","type":"object"}`), ""},

		{"result_offset", withProperty(`"result_offset":{"type":"integer"}`), reasonOffset},
		{"result_offset required", withTop(`"required":["result_offset"]`), reasonOffset},
		{"result_offset in a nested object", withProperty(`"o":{"properties":{"result_offset":{}}}`), ""},

		{"no properties", `{"type":"object"}`, reasonNoRepository},
		{"no repository argument", `{"type":"object","properties":{"path":{"type":"string"}}}`, reasonNoRepository},
		{"repository in another case", `{"type":"object","properties":{"Repo":{"type":"string"}}}`, reasonNoRepository},
		{"repository in a nested object", `{"type":"object","properties":{"o":{"properties":{"repo":{"type":"string"}}}}}`, reasonNoRepository},
		{"repository without a type", `{"type":"object","properties":{"repo":{}}}`, reasonNoRepository},
		{"repository as a list", `{"type":"object","properties":{"repo":{"type":"array"}}}`, reasonNoRepository},
		{"repository as a string or null", `{"type":"object","properties":{"repo":{"type":["string","null"]}}}`, reasonNoRepository},
		{"repository as true", `{"type":"object","properties":{"repo":true}}`, reasonNoRepository},

		{"properties as a list", `{"type":"object","properties":[]}`, reasonInvalid},
		{"nested properties as a list", withProperty(`"o":{"properties":[]}`), reasonInvalid},
		{"property as a text", withProperty(`"o":"string"`), reasonInvalid},
		{"property as true", withProperty(`"o":true`), ""},
		{"required as a text", withTop(`"required":"repo"`), reasonInvalid},
		{"required as null", withTop(`"required":null`), reasonInvalid},
		{"required with a number", withTop(`"required":["repo",1]`), reasonInvalid},
		{"required with an unknown name", withTop(`"required":["repo","path"]`), reasonRequired},
		{"required without the repository argument", `{"type":"object","required":["repo"],"properties":{}}`, reasonNoRepository},
		{
			"required with a second spelling",
			`{"type":"object","required":["Repo"],"properties":{"repo":{"type":"string"},"Repo":{}}}`, reasonRequired,
		},

		{"dependentRequired of keywords", withTop(`"dependentRequired":{"properties":["a b"],"$defs":[],"title":["repo"]}`), ""},
		{"secret in dependentRequired", withTop(`"dependentRequired":{"title":["` + secret + `"]}`), reasonSecret},
		{"dependencies of keywords", withTop(`"dependencies":{"properties":["a b"],"$defs":[],"title":true}`), ""},
		{"bad name in dependencies", withTop(`"dependencies":{"o":{"properties":{"a b":{}}}}`), reasonBadName},
		{"secret in dependencies", withTop(`"dependencies":{"o":["` + secret + `"]}`), reasonSecret},
		{"dependencies as a list", withTop(`"dependencies":[]`), reasonInvalid},
		{"dependency as a text", withTop(`"dependencies":{"o":"repo"}`), reasonInvalid},

		{"secret in an enum", withProperty(`"o":{"enum":["a","` + secret + `"]}`), reasonSecret},
		{"secret in the repository's enum", `{"type":"object","properties":{"repo":{"type":"string","enum":["` + secret + `"]}}}`, reasonSecret},
		{"secret in a default", withProperty(`"o":{"default":"` + secret + `"}`), reasonSecret},
		{"secret in the description of a default", withProperty(`"o":{"default":{"description":"` + secret + `"}}`), reasonSecret},
		{"secret as a name", withProperty(`"` + secret + `":{}`), reasonSecret},
		{"secret under an unknown keyword", withTop(`"x-note":["` + secret + `"]`), reasonSecret},
		{"secret in a description that is no text", withProperty(`"o":{"description":["` + secret + `"]}`), reasonSecret},
		{"text over the bound of the filter", withTop(`"x-note":"` + strings.Repeat("a ", 2<<20) + `a"`), reasonTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, reason, warning := fitOne(t, readFile(tt.schema))
			if reason != tt.reason || warning != "" {
				t.Fatalf("fit() reason = %q, warning = %q, want reason %q", reason, warning, tt.reason)
			}
			if reason != "" {
				return
			}
			if got := slices.Sorted(maps.Keys(f.properties)); !slices.Contains(got, "repo") {
				t.Errorf("properties = %v, want repo among them", got)
			}
		})
	}
}

// TestFitReasonIsStable checks that a schema with several faults always gives
// the same reason, since a new reason writes a log line (ADR 0023 decision 4).
func TestFitReasonIsStable(t *testing.T) {
	schema := `{"type":"object","properties":{"repo":{"type":"string"},"a b":{},` +
		`"c":{"default":"` + madeUpToken() + `"},"d":1,"e":{"properties":[]}}}`
	_, first, _ := fitOne(t, readFile(schema))
	for range 50 {
		if _, again, _ := fitOne(t, readFile(schema)); again != first {
			t.Fatalf("reason = %q, then %q", first, again)
		}
	}
}

func TestFitList(t *testing.T) {
	tool := func(name string, readOnly, destructive bool) ServerTool {
		return ServerTool{Name: name, InputSchema: json.RawMessage(repoSchema), ReadOnly: readOnly, Destructive: destructive}
	}
	tests := []struct {
		name              string
		list              []ServerTool
		wanted            []string
		fit               []string
		reasons, warnings map[string]string
	}{
		{name: "empty list", wanted: []string{"a"}, reasons: map[string]string{"a": reasonMissing}},
		{name: "nothing wanted", list: []ServerTool{tool("a", true, false)}},
		{
			name: "a tool nobody wants",
			list: []ServerTool{tool("a", true, false), tool("b", true, false)}, wanted: []string{"a"},
			fit: []string{"a"},
		},
		{
			name: "another case is another name",
			list: []ServerTool{tool("A", true, false)}, wanted: []string{"a"},
			reasons: map[string]string{"a": reasonMissing},
		},
		{
			name: "listed twice",
			list: []ServerTool{tool("a", true, false), tool("b", true, false), tool("a", true, false)}, wanted: []string{"a", "b"},
			fit: []string{"b"}, reasons: map[string]string{"a": reasonTwice},
		},
		{
			name: "readOnlyHint on a wanted tool",
			list: []ServerTool{tool("a", true, false), tool("b", false, false)}, wanted: []string{"a", "b"},
			fit: []string{"a"}, reasons: map[string]string{"b": reasonNotReadOnly},
		},
		{
			name: "readOnlyHint on a tool nobody wants",
			list: []ServerTool{tool("a", false, false), tool("b", true, false)}, wanted: []string{"a"},
			reasons: map[string]string{"a": reasonNotReadOnly},
		},
		{
			name: "no readOnlyHint",
			list: []ServerTool{tool("a", false, false), tool("b", false, false)}, wanted: []string{"a", "b"},
			fit: []string{"a", "b"}, warnings: map[string]string{"a": warningNoHint, "b": warningNoHint},
		},
		{
			name: "destructive with no readOnlyHint",
			list: []ServerTool{tool("a", false, true), tool("b", false, false)}, wanted: []string{"a", "b"},
			fit: []string{"b"}, reasons: map[string]string{"a": reasonDestructive}, warnings: map[string]string{"b": warningNoHint},
		},
		{
			name: "destructive and read only",
			list: []ServerTool{tool("a", true, true)}, wanted: []string{"a"},
			reasons: map[string]string{"a": reasonDestructive},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools, reasons, warnings := fit(tt.list, tt.wanted, "repo")
			if got := slices.Sorted(maps.Keys(tools)); !slices.Equal(got, tt.fit) {
				t.Errorf("fit tools = %v, want %v", got, tt.fit)
			}
			if !maps.Equal(reasons, tt.reasons) {
				t.Errorf("reasons = %v, want %v", reasons, tt.reasons)
			}
			if !maps.Equal(warnings, tt.warnings) {
				t.Errorf("warnings = %v, want %v", warnings, tt.warnings)
			}
		})
	}
}

// TestFitWarnsOfSecondSpelling covers a company tool that has a second
// argument the server could read in place of the repository.
func TestFitWarnsOfSecondSpelling(t *testing.T) {
	tool := readFile(`{"type":"object","properties":{"repo":{"type":"string"},"Repo":{"type":"string"}}}`)
	_, reason, warning := fitOne(t, tool)
	if reason != "" || warning != warningSpelling {
		t.Errorf("fit() reason = %q, warning = %q, want %q alone", reason, warning, warningSpelling)
	}
	tool.ReadOnly = false
	_, reason, warning = fitOne(t, tool)
	if reason != "" || !strings.Contains(warning, warningSpelling) || !strings.Contains(warning, warningNoHint) {
		t.Errorf("fit() reason = %q, warning = %q, want both warnings", reason, warning)
	}
}

// TestFitWarnsOfNearSpelling covers an argument whose name differs from the
// repository argument in its separators: calls with it are forwarded.
func TestFitWarnsOfNearSpelling(t *testing.T) {
	tests := []struct{ name, argument, repoArg, warning string }{
		{"dash for underscore", "repo-name", "repo_name", warningNearSpelling},
		{"camel case", "repoName", "repo_name", warningNearSpelling},
		{"dot and capitals", "REPO.Name", "repo_name", warningNearSpelling},
		{"separators added", "repo_name", "reponame", warningNearSpelling},
		{"letter case only", "Repo_Name", "repo_name", warningSpelling},
		{"longer name", "repo_name_2", "repo_name", ""},
		{"shorter name", "repo", "repo_name", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema := `{"type":"object","properties":{"` + tt.repoArg + `":{"type":"string"},"` + tt.argument + `":{"type":"string"}}}`
			tools, reasons, warnings := fit([]ServerTool{readFile(schema)}, []string{"read_file"}, tt.repoArg)
			if len(reasons) != 0 || warnings["read_file"] != tt.warning {
				t.Fatalf("fit() reasons = %v, warnings = %v, want %q alone", reasons, warnings, tt.warning)
			}
			args := `{"` + tt.repoArg + `":"acme/shop","` + tt.argument + `":"a"}`
			_, err := check(tools["read_file"], tt.repoArg, projectRepos, json.RawMessage(args))
			if refused := tt.warning == warningSpelling; (err != nil) != refused {
				t.Errorf("check() error = %v, want one: %v", err, refused)
			}
		})
	}
}

// TestFitWarnsOfBothSpellings checks that one warning does not hide the other.
func TestFitWarnsOfBothSpellings(t *testing.T) {
	_, _, warning := fitOne(t, readFile(`{"type":"object","properties":{"repo":{"type":"string"},"Repo":{},"re_po":{}}}`))
	if want := warningSpelling + "; " + warningNearSpelling; warning != want {
		t.Errorf("warning = %q, want %q", warning, want)
	}
}

// TestFitKeepsSecretNamedProperties checks that the schema is filtered string
// by string: as JSON, a property called password would lose its schema.
func TestFitKeepsSecretNamedProperties(t *testing.T) {
	const schema = `{"type":"object","required":["repo","page_token"],"properties":{"repo":{"type":"string"},` +
		`"page_token":{"type":"string","description":"The next page"},"key":{"type":"string","enum":["a","b"]},` +
		`"password":{"type":"integer","minimum":1e2,"maximum":12345678901234567890}}}`
	f := mustFit(t, schema)
	want, ok := decodeObject(json.RawMessage(schema))
	if !ok {
		t.Fatal("the fixture is no object")
	}
	if !reflect.DeepEqual(f.schema, want) {
		t.Errorf("schema = %v, want %v", f.schema, want)
	}
	if got := slices.Sorted(maps.Keys(f.properties)); !slices.Equal(got, []string{"key", "page_token", "password", "repo"}) {
		t.Errorf("properties = %v", got)
	}
}

// TestFitMasksDescriptions covers the texts that are shown as filtered: the
// title and description of the tool, and those at any depth of the schema.
func TestFitMasksDescriptions(t *testing.T) {
	secret := madeUpToken()
	tool := readFile(`{"type":"object","title":"t ` + secret + `","description":"d ` + secret + `","properties":{` +
		`"repo":{"type":"string","description":"r ` + secret + `"},` +
		`"title":{"items":{"title":"i ` + secret + `"}}}}`)
	tool.Title, tool.Description = "T "+secret, "D "+secret
	f, reason, _ := fitOne(t, tool)
	if reason != "" {
		t.Fatalf("fit() reason = %q, want a fit tool", reason)
	}
	const marker = "[REDACTED:github_token]"
	if f.title != "T "+marker || f.description != "D "+marker {
		t.Errorf("title = %q, description = %q", f.title, f.description)
	}
	want := `{"description":"d ` + marker + `","properties":{"repo":{"description":"r ` + marker + `","type":"string"},` +
		`"title":{"items":{"title":"i ` + marker + `"}}},"title":"t ` + marker + `","type":"object"}`
	if got := asJSON(t, f.schema); got != want {
		t.Errorf("schema = %s, want %s", got, want)
	}
}

// TestFitCutsAfterFilter puts a secret across each limit: cut first, the half
// left would pass the filter.
func TestFitCutsAfterFilter(t *testing.T) {
	secret := madeUpToken()
	title := strings.Repeat("a ", 95) + secret + " z"         // the secret starts at character 190
	description := strings.Repeat("é ", 1995) + secret + " z" // and at 3,990
	tool := readFile(`{"type":"object","properties":{"repo":{"type":"string","title":"` + title +
		`","description":"` + description + `"}}}`)
	tool.Title, tool.Description = title, description
	f, reason, _ := fitOne(t, tool)
	if reason != "" {
		t.Fatalf("fit() reason = %q, want a fit tool", reason)
	}
	repo := f.schema["properties"].(map[string]any)["repo"].(map[string]any)
	wantTitle, wantDescription := strings.Repeat("a ", 95), strings.Repeat("é ", 1995)
	if f.title != wantTitle || repo["title"] != wantTitle {
		t.Errorf("titles = %q and %q, want %q", f.title, repo["title"], wantTitle)
	}
	if f.description != wantDescription || repo["description"] != wantDescription {
		t.Errorf("descriptions end in %q and %q", tail(f.description), tail(fmt.Sprint(repo["description"])))
	}
}

// tail returns the end of s, for a message.
func tail(s string) string { return s[max(0, len(s)-40):] }

func TestFitCutsLongTexts(t *testing.T) {
	tool := readFile(repoSchema)
	tool.Title, tool.Description = strings.Repeat("é", 201), strings.Repeat("é ", 2001)
	f, reason, _ := fitOne(t, tool)
	if reason != "" || f.title != strings.Repeat("é", 200) || f.description != strings.Repeat("é ", 2000) {
		t.Errorf("fit() reason = %q, title of %d bytes, description of %d bytes", reason, len(f.title), len(f.description))
	}
}

// TestFitRemovesHeaderAnnotations checks that x-mcp-header is gone at every
// depth, and that an argument of that name is no annotation.
func TestFitRemovesHeaderAnnotations(t *testing.T) {
	f := mustFit(t, `{"type":"object","x-mcp-header":"A","properties":{"repo":{"type":"string","x-mcp-header":"B"},`+
		`"x-mcp-header":{"type":"string"},"o":{"type":"object","properties":{"p":{"items":[{"x-mcp-header":{"a":1}}]}}}}}`)
	const want = `{"properties":{"o":{"properties":{"p":{"items":[{}]}},"type":"object"},` +
		`"repo":{"type":"string"},"x-mcp-header":{"type":"string"}},"type":"object"}`
	if got := asJSON(t, f.schema); got != want {
		t.Errorf("schema = %s, want %s", got, want)
	}
}

// TestFitFilterFailure uses a text over the filter's bound, which it refuses.
func TestFitFilterFailure(t *testing.T) {
	long := strings.Repeat("a ", 2<<20) + "a"
	for _, tool := range []ServerTool{
		{Name: "a", Title: long, InputSchema: json.RawMessage(repoSchema), ReadOnly: true},
		{Name: "a", Description: long, InputSchema: json.RawMessage(repoSchema), ReadOnly: true},
	} {
		if _, reason, _ := fitOne(t, tool); reason != reasonFilter {
			t.Errorf("fit() reason = %q, want %q", reason, reasonFilter)
		}
	}
}

// TestFitDropsServerEnum checks that no repository the server names is kept, and
// that another argument keeps its own.
func TestFitDropsServerEnum(t *testing.T) {
	const values = `"enum":["acme/other"],"const":"acme/other","default":"acme/other","examples":["acme/other"]`
	f := mustFit(t, `{"type":"object","properties":{"path":{`+values+`},"repo":{"type":"string",`+values+`}}}`)
	const want = `{"properties":{"path":{"const":"acme/other","default":"acme/other","enum":["acme/other"],` +
		`"examples":["acme/other"]},"repo":{"type":"string"}},"type":"object"}`
	if got := asJSON(t, f.schema); got != want {
		t.Errorf("schema = %s, want %s", got, want)
	}
}

// TestFitKeepsDependencies checks that the names there are no keywords: none is
// removed as an annotation, and a schema under one still loses its own.
func TestFitKeepsDependencies(t *testing.T) {
	f := mustFit(t, `{"type":"object","properties":{"repo":{"type":"string"}},"dependentRequired":{"x-mcp-header":["repo"]},`+
		`"dependencies":{"x-mcp-header":["repo"],"o":{"x-mcp-header":"A","required":["repo"]}}}`)
	const want = `{"dependencies":{"o":{"required":["repo"]},"x-mcp-header":["repo"]},` +
		`"dependentRequired":{"x-mcp-header":["repo"]},"properties":{"repo":{"type":"string"}},"type":"object"}`
	if got := asJSON(t, f.schema); got != want {
		t.Errorf("schema = %s, want %s", got, want)
	}
}

// shownSchema is the part of an announced schema the tests read.
type shownSchema struct {
	Type       string
	Required   []string
	Properties map[string]struct {
		Type        string
		Enum        []string
		Minimum     *int
		Description string
	}
}

// define returns the definition of f for repos and its decoded schema.
func define(t *testing.T, f fitTool, repos ...string) (Definition, shownSchema) {
	t.Helper()
	d, err := f.definition("repo", repos)
	if err != nil {
		t.Fatalf("definition() error = %v", err)
	}
	var s shownSchema
	if err := json.Unmarshal(d.InputSchema, &s); err != nil {
		t.Fatalf("definition() schema %s: %v", d.InputSchema, err)
	}
	return d, s
}

func TestDefinition(t *testing.T) {
	f := mustFit(t, `{"type":"object","required":["path","repo","path"],"additionalProperties":false,"properties":{`+
		`"repo":{"type":"string","enum":["acme/other"],"description":"Owner & name"},"path":{"type":"string"}}}`)
	before := asJSON(t, f.schema)

	d, s := define(t, f, "acme/shop", "acme/shop-api")
	if s.Type != "object" {
		t.Errorf("type = %q, want object", s.Type)
	}
	if got := s.Properties["repo"]; !slices.Equal(got.Enum, []string{"acme/shop", "acme/shop-api"}) ||
		got.Type != "string" || got.Description != "Owner & name" {
		t.Errorf("repo = %+v, want the project's repositories as its enum", got)
	}
	if !slices.Equal(s.Required, []string{"path", "repo"}) {
		t.Errorf("required = %v, want path and repo once", s.Required)
	}
	offset := s.Properties[OffsetArg]
	if offset.Type != "integer" || offset.Minimum == nil || *offset.Minimum != 0 || offset.Description == "" {
		t.Errorf("%s = %+v, want an integer from 0", OffsetArg, offset)
	}
	if len(s.Properties) != 3 {
		t.Errorf("properties = %v, want repo, path and %s", s.Properties, OffsetArg)
	}
	if d.Title != "Read a file" || !strings.HasPrefix(d.Description, "Reads one file.\n\n") {
		t.Errorf("title = %q, description = %q", d.Title, d.Description)
	}
	for _, want := range []string{OffsetArg, "same arguments", "[REDACTED:"} {
		if !strings.Contains(d.Description, want) {
			t.Errorf("description = %q, want %q in it", d.Description, want)
		}
	}

	// Another project sees its own repositories only.
	_, s = define(t, f, "acme/billing")
	if got := s.Properties["repo"].Enum; !slices.Equal(got, []string{"acme/billing"}) {
		t.Errorf("enum for another project = %v", got)
	}
	again, _ := define(t, f, "acme/shop", "acme/shop-api")
	if string(again.InputSchema) != string(d.InputSchema) || again.Description != d.Description {
		t.Errorf("definition() again = %+v, want %+v", again, d)
	}
	if after := asJSON(t, f.schema); after != before {
		t.Errorf("definition() changed the tool: %s, want %s", after, before)
	}
}

func TestDefinitionAddsRequired(t *testing.T) {
	_, s := define(t, mustFit(t, repoSchema), "acme/shop")
	if !slices.Equal(s.Required, []string{"repo"}) {
		t.Errorf("required = %v, want repo", s.Required)
	}
}

// TestDefinitionOfAToolWithoutTexts checks that a server that says nothing of
// its tool still gives a description of what is ours.
func TestDefinitionOfAToolWithoutTexts(t *testing.T) {
	tool := readFile(repoSchema)
	tool.Title, tool.Description = "", ""
	f, _, _ := fitOne(t, tool)
	d, _ := define(t, f, "acme/shop")
	if d.Title != "" || d.Description != definitionNote {
		t.Errorf("definition() = %+v, want only the note", d)
	}
}

// TestDefinitionWithoutRepositories checks that no empty enum is announced.
func TestDefinitionWithoutRepositories(t *testing.T) {
	d, err := mustFit(t, repoSchema).definition("repo", nil)
	if err == nil || !reflect.DeepEqual(d, Definition{}) {
		t.Errorf("definition() = %+v, %v, want an error alone", d, err)
	}
}

// FuzzFit checks that no schema panics, that judging it again gives the same,
// and that a fit one gives a definition that still holds what the check of a
// call relies on.
func FuzzFit(f *testing.F) {
	f.Add([]byte(repoSchema))
	f.Add([]byte(checkSchema))
	f.Add([]byte(`{"type":"object","required":["repo"],"x-mcp-header":1,"$defs":{"a":{"title":"b","default":{}}},` +
		`"properties":{"repo":{"type":"string","enum":[]},"o":{"properties":{"p":{"items":[true]}}}}}`))
	f.Fuzz(func(t *testing.T, schema []byte) {
		list := []ServerTool{{Name: "a", InputSchema: schema, ReadOnly: true}}
		tools, reasons, warnings := fit(list, []string{"a"}, "repo")
		againTools, againReasons, againWarnings := fit(list, []string{"a"}, "repo")
		if !reflect.DeepEqual(tools, againTools) || !maps.Equal(reasons, againReasons) || !maps.Equal(warnings, againWarnings) {
			t.Fatalf("fit(%q) = %v, %v, %v, then something else", schema, tools, reasons, warnings)
		}
		tool, ok := tools["a"]
		if ok == (reasons["a"] != "") {
			t.Fatalf("fit(%q) = %v, with reason %q", schema, ok, reasons["a"])
		}
		if !ok {
			return
		}
		d, err := tool.definition("repo", projectRepos)
		if err != nil {
			t.Fatalf("definition() of %q error = %v", schema, err)
		}
		shown, ok := decodeObject(d.InputSchema)
		if !ok || shown["type"] != "object" {
			t.Fatalf("definition() of %q = %s, want an object schema", schema, d.InputSchema)
		}
		required, ok := requiredNames(shown)
		if !ok || !slices.Contains(required, "repo") || slices.Contains(required, OffsetArg) {
			t.Fatalf("definition() of %q requires %v", schema, required)
		}
		repo := shown["properties"].(map[string]any)["repo"].(map[string]any)
		if repo["type"] != "string" || !reflect.DeepEqual(repo["enum"], []any{"acme/shop", "acme/shop-api"}) {
			t.Fatalf("definition() of %q gives repo as %v", schema, repo)
		}
	})
}
