package companymcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The bounds of a definition (ADR 0023 decision 4).
const (
	maxSchemaBytes      = 16 << 10 // as compact JSON
	maxSchemaDepth      = 32       // objects and lists, the schema itself the first
	maxPropertyName     = 64
	maxTitleChars       = 200
	maxDescriptionChars = 4000
)

// The fixed reasons why a tool is not offered, one for each condition of ADR
// 0023 decision 4. They are logged, so none repeats anything of the server's.
const (
	reasonMissing      = "the company MCP does not list it"
	reasonTwice        = "the company MCP lists it more than once"
	reasonDestructive  = "the company MCP marks it as destructive"
	reasonNotReadOnly  = "the company MCP marks other tools as read-only and not this one"
	reasonNotObject    = `its input schema is not one JSON object with "type": "object"`
	reasonTooDeep      = "its input schema is over 32 levels deep"
	reasonTooLarge     = "its input schema is over 16 KiB"
	reasonChoice       = "its input schema has a choice, a $ref or patternProperties at its top level"
	reasonInvalid      = "its input schema is not valid JSON Schema"
	reasonBadName      = "an argument has a name that Claude cannot be offered"
	reasonOffset       = "it has an argument called result_offset"
	reasonNoRepository = "it has no text argument with the name in COMPANY_MCP_REPO_ARG"
	reasonRequired     = "its input schema requires an argument that a call may not give"
	reasonSecret       = "the secret filter would change its input schema"
	reasonFilter       = "the secret filter failed on its definition"
)

// The fixed warnings of a tool that is offered (ADR 0023 decision 4). Those of
// a second name for the repository are for the operator: nothing here can tell
// what the company MCP does with it.
const (
	warningNoHint = "the company MCP marks no tool as read-only, so nothing says that this one only reads"
	// warningSpelling is of a name such as Repo beside repo.
	warningSpelling = "it has an argument that is the repository argument in another letter case; calls that give it are refused"
	// warningNearSpelling is of a name such as repoName beside repo_name.
	warningNearSpelling = "it has an argument whose name differs from the repository argument only in separators and letter case; " +
		"calls that give it are forwarded unchecked, so look at what it does"
)

// definitionNote ends the description of every proxied tool: how to read a
// long answer, and what a marker is (ADR 0023 decision 7, ADR 0021 decision 2).
const definitionNote = "A long answer comes in parts: its last line then gives the " + OffsetArg +
	" of the next part. Call again with the same arguments and that " + OffsetArg + " to read it. " +
	"Secrets in the answer are masked: a [REDACTED:…] marker stands where one was."

// offsetDescription describes result_offset.
const offsetDescription = "Where the part to read starts, in characters, as the last line of the part before it says. " +
	"Leave it out for the first part."

// Definition is what Claude is told of a proxied tool for one project (ADR
// 0023 decision 5).
type Definition struct {
	Title, Description string
	// InputSchema is an object with "type":"object".
	InputSchema json.RawMessage
}

// fitTool is a tool that may be offered (ADR 0023 decision 4). Its texts are
// filtered and cut. Nothing changes it once fit has made it.
type fitTool struct {
	title, description string
	// schema is the input schema as it is announced, but for what definition
	// adds: the enum of the repository argument, which here names no
	// repository, and result_offset.
	schema map[string]any
	// properties are the names of the arguments of the company's schema.
	properties map[string]struct{}
}

// fit judges the whole list of the company MCP and returns the tools of wanted
// that may be offered (ADR 0023 decision 4). Each other name of wanted has a
// fixed reason in reasons, and a tool in tools may have an entry in warnings,
// one or more of the fixed texts, that the operator should read. The same list
// always gives the same texts. repoArg is the name of the repository argument.
func fit(list []ServerTool, wanted []string, repoArg string) (tools map[string]fitTool, reasons, warnings map[string]string) {
	tools = make(map[string]fitTool, len(wanted))
	reasons, warnings = map[string]string{}, map[string]string{}

	listed := make(map[string][]ServerTool, len(wanted))
	for _, name := range wanted {
		listed[name] = nil
	}
	annotated := false // the server marks at least one tool as read-only
	for _, tool := range list {
		annotated = annotated || tool.ReadOnly
		if same, ok := listed[tool.Name]; ok {
			listed[tool.Name] = append(same, tool)
		}
	}

	for name, same := range listed {
		reason := ""
		switch {
		case len(same) == 0:
			reason = reasonMissing
		case len(same) > 1:
			reason = reasonTwice
		case same[0].Destructive:
			reason = reasonDestructive
		case annotated && !same[0].ReadOnly:
			reason = reasonNotReadOnly
		}
		if reason != "" {
			reasons[name] = reason
			continue
		}
		tool, reason := fitDefinition(same[0], repoArg)
		if reason != "" {
			reasons[name] = reason
			continue
		}
		tools[name] = tool
		var warned []string
		if !annotated {
			warned = append(warned, warningNoHint)
		}
		second, near := otherSpellings(tool.properties, repoArg)
		if second {
			warned = append(warned, warningSpelling)
		}
		if near {
			warned = append(warned, warningNearSpelling)
		}
		if len(warned) > 0 {
			warnings[name] = strings.Join(warned, "; ")
		}
	}
	return tools, reasons, warnings
}

// otherSpellings reports whether properties holds repoArg in another letter
// case too (second), and whether it holds a name that differs from it in its
// separators (near), such as repoName beside repo_name.
func otherSpellings(properties map[string]struct{}, repoArg string) (second, near bool) {
	for name := range properties {
		switch {
		case name == repoArg:
		case isSecondSpelling(name, repoArg):
			second = true
		case bareName(name) == bareName(repoArg):
			near = true
		}
	}
	return second, near
}

// separators takes the separators out of the name of an argument.
var separators = strings.NewReplacer("_", "", "-", "", ".", "")

// bareName returns name without its separators and letter case.
func bareName(name string) string { return strings.ToLower(separators.Replace(name)) }

// isSecondSpelling reports whether name is repoArg but for its letter case. A
// server that ignores the case may read such a member in place of repoArg.
func isSecondSpelling(name, repoArg string) bool {
	return name != repoArg && strings.EqualFold(name, repoArg)
}

// fitDefinition judges the schema and the texts of one tool. reason is "" when
// it is fit, else a fixed text, and the tool is then empty.
func fitDefinition(tool ServerTool, repoArg string) (f fitTool, reason string) {
	schema, ok := decodeObject(tool.InputSchema)
	if !ok || schema["type"] != "object" {
		return fitTool{}, reasonNotObject
	}
	if tooDeep(schema, maxSchemaDepth) {
		return fitTool{}, reasonTooDeep
	}
	compact, err := encodeJSON(schema)
	if err != nil {
		return fitTool{}, reasonInvalid
	}
	if len(compact) > maxSchemaBytes {
		return fitTool{}, reasonTooLarge
	}
	properties, reason := topLevel(schema, repoArg)
	if reason != "" {
		return fitTool{}, reason
	}
	if reason := cleanSchema(schema); reason != "" {
		return fitTool{}, reason
	}
	title, ok := shownText(tool.Title, maxTitleChars)
	if !ok {
		return fitTool{}, reasonFilter
	}
	description, ok := shownText(tool.Description, maxDescriptionChars)
	if !ok {
		return fitTool{}, reasonFilter
	}
	// topLevel has checked both. The repositories of the project take the place of
	// any the server names.
	repo := schema["properties"].(map[string]any)[repoArg].(map[string]any)
	for _, keyword := range []string{"enum", "const", "default", "examples"} {
		delete(repo, keyword)
	}
	return fitTool{title: title, description: description, schema: schema, properties: properties}, ""
}

// topLevel checks the top level of a schema, which the check of a call relies
// on, and returns the names of its arguments, or a fixed reason.
func topLevel(schema map[string]any, repoArg string) (names map[string]struct{}, reason string) {
	for _, keyword := range []string{"oneOf", "anyOf", "allOf", "not", "if", "$ref", "patternProperties"} {
		if _, ok := schema[keyword]; ok {
			return nil, reasonChoice
		}
	}
	required, ok := requiredNames(schema)
	if !ok {
		return nil, reasonInvalid
	}
	value, ok := schema["properties"]
	if !ok {
		return nil, reasonNoRepository
	}
	properties, ok := value.(map[string]any)
	if !ok {
		return nil, reasonInvalid
	}
	if _, ok := properties[OffsetArg]; ok || slices.Contains(required, OffsetArg) {
		return nil, reasonOffset
	}
	if repo, ok := properties[repoArg].(map[string]any); !ok || repo["type"] != "string" {
		return nil, reasonNoRepository
	}
	names = make(map[string]struct{}, len(properties))
	for name := range properties {
		names[name] = struct{}{}
	}
	for _, name := range required {
		// No call could pass: check refuses both.
		if _, ok := names[name]; !ok || isSecondSpelling(name, repoArg) {
			return nil, reasonRequired
		}
	}
	return names, ""
}

// requiredNames returns the top-level required of a schema, nil when it has
// none. It is false when required is not a list of texts.
func requiredNames(schema map[string]any) ([]string, bool) {
	value, ok := schema["required"]
	if !ok {
		return nil, true
	}
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(list))
	for _, item := range list {
		name, ok := item.(string)
		if !ok {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

// place says how cleanValue reads an object.
type place uint8

const (
	placeSchema       place = iota // its members are keywords of JSON Schema
	placeNames                     // its members are names, each with a schema
	placeDependencies              // its members are names, each with a schema or a list of names
	placeData                      // its members are no schema: an example, a value or lists of names
)

// memberPlaces are the keywords whose value is not read as a schema. The value
// of any other keyword, known or not, is.
var memberPlaces = map[string]place{
	"properties":        placeNames,
	"patternProperties": placeNames,
	"$defs":             placeNames,
	"definitions":       placeNames,
	"dependentSchemas":  placeNames,
	"dependencies":      placeDependencies,
	"dependentRequired": placeData,
	"default":           placeData,
	"const":             placeData,
	"enum":              placeData,
	"examples":          placeData,
}

// cleanSchema makes schema what may be announced, in place (ADR 0023 decision
// 4): it removes the x-mcp-header annotations, shows each title and
// description as filtered and cut, and checks every name under a properties.
// It returns a fixed reason when the filter changes any other string, names
// included, or fails. The schema is filtered string by string, since the
// filter for JSON would replace the schema of an argument called page_token.
func cleanSchema(schema map[string]any) (reason string) {
	return cleanObject(schema, placeSchema)
}

// cleanValue is cleanSchema for a value at a place.
func cleanValue(value any, at place) (reason string) {
	switch value := value.(type) {
	case string:
		return unchanged(value)
	case []any:
		for _, item := range value {
			if reason := cleanValue(item, at); reason != "" {
				return reason
			}
		}
	case map[string]any:
		return cleanObject(value, at)
	}
	return ""
}

// cleanObject is cleanSchema for an object at a place. It reads the members in
// order, so that the same object always gives the same reason.
func cleanObject(object map[string]any, at place) (reason string) {
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if reason := unchanged(name); reason != "" {
			return reason
		}
		value := object[name]
		next := at
		switch at {
		case placeNames, placeDependencies:
			next = placeSchema
			if _, ok := value.([]any); ok && at == placeDependencies {
				next = placeData
			} else if !isSchema(value) {
				return reasonInvalid
			}
		case placeSchema:
			if name == "x-mcp-header" {
				delete(object, name)
				continue
			}
			if text, ok := value.(string); ok && (name == "title" || name == "description") {
				limit := maxTitleChars
				if name == "description" {
					limit = maxDescriptionChars
				}
				shown, ok := shownText(text, limit)
				if !ok {
					return reasonFilter
				}
				object[name] = shown
				continue
			}
			if next = memberPlaces[name]; next == placeNames || next == placeDependencies {
				members, ok := value.(map[string]any)
				if !ok {
					return reasonInvalid
				}
				if name == "properties" && !validNames(members) {
					return reasonBadName
				}
			}
		}
		if reason := cleanValue(value, next); reason != "" {
			return reason
		}
	}
	return ""
}

// isSchema reports whether value has the form of a JSON Schema: an object or a
// boolean.
func isSchema(value any) bool {
	switch value.(type) {
	case map[string]any, bool:
		return true
	}
	return false
}

// validNames reports whether every name of properties is one the Anthropic API
// takes: 1 to 64 of [A-Za-z0-9_.-] (ADR 0023 decision 4).
func validNames(properties map[string]any) bool {
	for name := range properties {
		if name == "" || len(name) > maxPropertyName {
			return false
		}
		for i := range len(name) {
			c := name[i]
			letter := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
			digit := '0' <= c && c <= '9'
			if !letter && !digit && strings.IndexByte("_.-", c) < 0 {
				return false
			}
		}
	}
	return true
}

// filterText filters a text of a definition as free text. A commit SHA stays,
// as in any tool output (ADR 0003 §5).
func filterText(s string) (string, error) {
	return secretfilter.Text(s, secretfilter.Options{ToolOutput: true})
}

// unchanged returns "" when the filter leaves s as it is, else a fixed reason.
func unchanged(s string) (reason string) {
	filtered, err := filterText(s)
	switch {
	case err != nil:
		return reasonFilter
	case filtered != s:
		return reasonSecret
	}
	return ""
}

// shownText filters s and then cuts it to limit characters, never inside a
// marker. It is false when the filter failed.
func shownText(s string, limit int) (string, bool) {
	filtered, err := filterText(s)
	if err != nil {
		return "", false
	}
	shown, _ := secretfilter.Cut(filtered, limit)
	return shown, true
}

// tooDeep reports whether value nests objects and lists over levels deep.
func tooDeep(value any, levels int) bool {
	var members []any
	switch value := value.(type) {
	case map[string]any:
		members = slices.Collect(maps.Values(value))
	case []any:
		members = value
	default:
		return false
	}
	return levels == 0 || slices.ContainsFunc(members, func(member any) bool {
		return tooDeep(member, levels-1)
	})
}

// errNoRepository reports that there is nothing to announce for a project: with
// no repository the enum would be empty, which is not valid JSON Schema.
var errNoRepository = errors.New("companymcp: no repository to announce")

// definition returns what is announced of the tool to a run whose project has
// repos (ADR 0023 decisions 5 and 7): the repository argument takes one of
// repos and is required, and result_offset is added. The tool itself stays as
// it is. The same repos always give the same bytes.
func (f fitTool) definition(repoArg string, repos []string) (Definition, error) {
	if len(repos) == 0 {
		return Definition{}, errNoRepository
	}
	// topLevel has checked that both are objects, and a clone of each level
	// that changes leaves f alone.
	properties := maps.Clone(f.schema["properties"].(map[string]any))
	repo := maps.Clone(properties[repoArg].(map[string]any))
	repo["enum"] = repos
	properties[repoArg] = repo
	properties[OffsetArg] = map[string]any{"type": "integer", "minimum": 0, "description": offsetDescription}

	names, _ := requiredNames(f.schema)
	required := make([]string, 0, len(names)+1)
	seen := make(map[string]struct{}, len(names)+1)
	for _, name := range append(names, repoArg) {
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			required = append(required, name)
		}
	}

	schema := maps.Clone(f.schema)
	schema["properties"] = properties
	schema["required"] = required
	raw, err := encodeJSON(schema)
	if err != nil {
		return Definition{}, err
	}
	description := definitionNote
	if f.description != "" {
		description = f.description + "\n\n" + definitionNote
	}
	return Definition{Title: f.title, Description: description, InputSchema: raw}, nil
}

// decodeObject decodes raw when it is one JSON object, in valid UTF-8, with no
// member given twice at any depth and nothing after it. Numbers keep their
// text, as json.Number.
func decodeObject(raw json.RawMessage) (map[string]any, bool) {
	// encoding/json would keep the last of two equal members and replace
	// invalid UTF-8. IsValid refuses both, and compares the names unescaped.
	if !raw.IsValid() {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var object map[string]any
	if err := dec.Decode(&object); err != nil {
		return nil, false
	}
	return object, object != nil // null gives nil
}

// errEncode stands for an error of encoding/json, whose text may quote a value.
var errEncode = errors.New("companymcp: value is not valid JSON")

// encodeJSON returns v as compact JSON with the members in order and the
// numbers as their text.
func encodeJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, errEncode
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
