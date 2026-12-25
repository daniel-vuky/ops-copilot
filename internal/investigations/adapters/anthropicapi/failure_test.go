package anthropicapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// failureKinds returns the value of every failureKind constant by its name, as
// the package's source declares them, so that a new one cannot be missed.
func failureKinds(t *testing.T) map[string]failureKind {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]failureKind{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			if typ, ok := spec.Type.(*ast.Ident); !ok || typ.Name != "failureKind" {
				return true
			}
			for i, id := range spec.Names {
				if i >= len(spec.Values) {
					t.Fatalf("%s has no value of its own", id.Name)
				}
				lit, ok := spec.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("%s is not a plain string", id.Name)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: %v", id.Name, err)
				}
				kinds[id.Name] = failureKind(value)
			}
			return true
		})
	}
	return kinds
}

func TestFailureTexts(t *testing.T) {
	t.Parallel()

	kinds := failureKinds(t)
	if kinds["failStatus"] != failStatus || kinds["failIncomplete"] != failIncomplete {
		t.Fatalf("the constants found are %v", kinds)
	}
	seen := map[string]string{}
	for name, kind := range kinds {
		text := (&failure{kind: kind}).Error()
		if text == "" {
			t.Errorf("%s has no text", name)
		}
		if other, ok := seen[text]; ok {
			t.Errorf("%s and %s have the same text", name, other)
		}
		seen[text] = name
	}
	if len(failureTexts) != len(kinds) {
		t.Errorf("%d texts for %d kinds", len(failureTexts), len(kinds))
	}
}

func TestKnownNames(t *testing.T) {
	t.Parallel()

	types := []anthropic.ErrorType{
		anthropic.ErrorTypeInvalidRequestError,
		anthropic.ErrorTypeAuthenticationError,
		anthropic.ErrorTypeBillingError,
		anthropic.ErrorTypePermissionError,
		anthropic.ErrorTypeNotFoundError,
		anthropic.ErrorTypeRateLimitError,
		anthropic.ErrorTypeTimeoutError,
		anthropic.ErrorTypeAPIError,
		anthropic.ErrorTypeOverloadedError,
		anthropic.ErrorTypeMemoryPreconditionFailedError,
		anthropic.ErrorTypeMemoryPathConflictError,
		anthropic.ErrorTypeConflictError,
	}
	for _, name := range types {
		if got := knownErrorType(name); got != string(name) {
			t.Errorf("knownErrorType(%q) = %q", name, got)
		}
	}
	for _, name := range []anthropic.ErrorType{"", "sentinel_error", "Invalid_Request_Error"} {
		if got := knownErrorType(name); got != "other" {
			t.Errorf("knownErrorType(%q) = %q, want other", name, got)
		}
	}

	categories := []anthropic.RefusalStopDetailsCategory{
		anthropic.RefusalStopDetailsCategoryCyber,
		anthropic.RefusalStopDetailsCategoryBio,
		anthropic.RefusalStopDetailsCategoryFrontierLLM,
		anthropic.RefusalStopDetailsCategoryReasoningExtraction,
		anthropic.RefusalStopDetailsCategoryGeneralHarms,
		anthropic.RefusalStopDetailsCategoryCryptanalysis,
	}
	for _, name := range categories {
		if got := knownCategory(name); got != string(name) {
			t.Errorf("knownCategory(%q) = %q", name, got)
		}
	}
	if got := knownCategory("sentinel"); got != "other" {
		t.Errorf("knownCategory of an unknown one = %q, want other", got)
	}
	// The API may name no category.
	if got := knownCategory(""); got != "" {
		t.Errorf("knownCategory of none = %q, want none", got)
	}
}

func TestAskRequestID(t *testing.T) {
	t.Parallel()

	letters := strings.Repeat("a", 64)
	tests := []struct{ name, id, want string }{
		{"short", "req_abc123", "req_abc123"},
		{"longest", "req_" + letters, "req_" + letters},
		{"empty", "req_", ""},
		{"too long", "req_" + letters + "a", ""},
		{"space", "req_a b", ""},
		{"hyphen", "req_a-b", ""},
		{"underscore", "req_a_b", ""},
		{"no prefix", "xyz", ""},
		{"absent", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeAPI(t)
			f.Play(
				fakeAnswer{Blocks: []fakeBlock{textBlock("hi")}, Stop: "end_turn"}.Reply(tt.id),
				errorReply(400, "invalid_request_error", "no", map[string]string{"Request-Id": tt.id}),
			)
			c := newTestClient(f)
			got, err := c.ask(t.Context(), testParams(), ignoreText)
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			if got.requestID != tt.want {
				t.Errorf("the answer's request id = %q, want %q", got.requestID, tt.want)
			}
			_, err = c.ask(t.Context(), testParams(), ignoreText)
			if fail := asFailure(t, err); fail.requestID != tt.want {
				t.Errorf("the failure's request id = %q, want %q", fail.requestID, tt.want)
			}
		})
	}
}
