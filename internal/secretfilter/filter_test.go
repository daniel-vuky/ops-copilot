package secretfilter_test

import (
	"errors"
	"go/build"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

func TestTextFailsClosed(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("a", secretfilter.MaxInput-len(awsKey)-1) + " " + awsKey + "x"
	got, err := secretfilter.Text(big, secretfilter.Options{})
	if !errors.Is(err, secretfilter.ErrInput) {
		t.Fatalf("Text(4 MiB + 1) error = %v, want ErrInput", err)
	}
	if got != "" {
		t.Errorf("Text(4 MiB + 1) returned %d bytes of output, want none", len(got))
	}
	if strings.Contains(err.Error(), awsKey) || strings.Contains(err.Error(), "aaaa") {
		t.Errorf("error text %q quotes the input", err)
	}

	// Exactly MaxInput is accepted and filtered.
	atLimit := big[:secretfilter.MaxInput]
	got, err = secretfilter.Text(atLimit, secretfilter.Options{})
	if err != nil {
		t.Fatalf("Text(4 MiB): %v", err)
	}
	if want := atLimit[:len(atLimit)-len(awsKey)] + redacted("aws_access_key"); got != want {
		t.Errorf("Text(4 MiB) did not redact the key at the end")
	}
}

func TestErrorTextsAreFixed(t *testing.T) {
	t.Parallel()
	if got, want := secretfilter.ErrInput.Error(), "secretfilter: input refused"; got != want {
		t.Errorf("ErrInput = %q, want %q", got, want)
	}
	if got, want := secretfilter.ErrInternal.Error(), "secretfilter: internal failure"; got != want {
		t.Errorf("ErrInternal = %q, want %q", got, want)
	}
}

// TestNoLoggerNoNetwork checks that the filter cannot log a matched value or
// reach the network or the file system (ADR 0003 §5, ADR 0012 §10): its
// non-test files import only the standard library packages listed here. A
// new import is added to the list only when it can neither log, print, nor
// reach the file system, the network or a process (never log, log/slog,
// fmt, net, net/http, os, os/exec, io/fs or syscall).
func TestNoLoggerNoNetwork(t *testing.T) {
	t.Parallel()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	if len(pkg.GoFiles) == 0 {
		t.Fatal("no Go files found")
	}
	allowed := map[string]bool{
		"bytes":           true,
		"encoding/base64": true,
		"encoding/json":   true,
		"errors":          true,
		"io":              true,
		"math":            true,
		"regexp":          true,
		"strings":         true,
		"unicode/utf8":    true,
	}
	for _, imp := range pkg.Imports {
		if !allowed[imp] {
			t.Errorf("package imports %q, which is not on the allowlist", imp)
		}
	}
}
