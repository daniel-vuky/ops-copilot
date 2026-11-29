package sqlite

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// TestLibcMatchesSQLiteRequirement fails when the modernc.org/libc version
// selected in this module differs from the one modernc.org/sqlite's own
// go.mod requires. The driver is only tested against that exact libc, so a
// libc bump on its own (for example by MVS through another dependency) must
// fail the build (see the package comment in sqlite.go).
func TestLibcMatchesSQLiteRequirement(t *testing.T) {
	// The template prints " => <path> <version>" for a replaced module, which
	// moduleVersion rejects.
	sqliteVersion, err := moduleVersion("modernc.org/sqlite", goOutput(t, exec.CommandContext(t.Context(),
		"go", "list", "-m", "-f", "{{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}",
		"modernc.org/sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	libcVersion, err := moduleVersion("modernc.org/libc", goOutput(t, exec.CommandContext(t.Context(),
		"go", "list", "-m", "-f", "{{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}",
		"modernc.org/libc")))
	if err != nil {
		t.Fatal(err)
	}
	graph := goOutput(t, exec.CommandContext(t.Context(), "go", "mod", "graph"))

	want, err := requiredLibc(graph, sqliteVersion)
	if err != nil {
		t.Fatal(err)
	}
	if libcVersion != want {
		t.Fatalf("modernc.org/libc is %s, but modernc.org/sqlite@%s requires modernc.org/libc@%s: "+
			"upgrade the two together, never libc on its own", libcVersion, sqliteVersion, want)
	}
}

func TestRequiredLibc(t *testing.T) {
	const graph = "github.com/daniel-vuky/ops-copilot modernc.org/sqlite@v1.62.0\n" +
		"github.com/daniel-vuky/ops-copilot modernc.org/libc@v1.81.0\n" +
		"modernc.org/sqlite@v1.62.0 golang.org/x/sys@v0.49.0\n" +
		"modernc.org/sqlite@v1.62.0 modernc.org/libc@v1.80.1\n" +
		"modernc.org/sqlite@v1.61.0 modernc.org/libc@v1.79.0\n" +
		"modernc.org/sqlite@v1.62.0 modernc.org/libcx@v9.9.9\n"

	tests := []struct {
		name    string
		graph   string
		sqlite  string
		want    string
		wantErr bool
	}{
		{name: "edge present", graph: graph, sqlite: "v1.62.0", want: "v1.80.1"},
		{name: "other sqlite version", graph: graph, sqlite: "v1.61.0", want: "v1.79.0"},
		{name: "edge missing", graph: graph, sqlite: "v1.63.0", wantErr: true},
		{name: "empty graph", graph: "", sqlite: "v1.62.0", wantErr: true},
		{
			name:    "empty libc version",
			graph:   "modernc.org/sqlite@v1.62.0 modernc.org/libc@\n",
			sqlite:  "v1.62.0",
			wantErr: true,
		},
		{
			name: "conflicting edges",
			graph: "modernc.org/sqlite@v1.62.0 modernc.org/libc@v1.80.1\n" +
				"modernc.org/sqlite@v1.62.0 modernc.org/libc@v1.80.2\n",
			sqlite:  "v1.62.0",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := requiredLibc(tt.graph, tt.sqlite)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("requiredLibc() = %q, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("requiredLibc() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("requiredLibc() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestModuleVersion(t *testing.T) {
	tests := []struct {
		name    string
		out     string
		want    string
		wantErr bool
	}{
		{name: "plain version", out: "v1.80.1", want: "v1.80.1"},
		{name: "replaced by another version", out: "v1.80.1 => modernc.org/libc v1.80.0", wantErr: true},
		{name: "replaced by a local directory", out: "v1.80.1 => ../libc ", wantErr: true},
		{name: "empty output", out: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := moduleVersion("modernc.org/libc", tt.out)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("moduleVersion() = %q, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("moduleVersion() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("moduleVersion() = %q, want %q", got, tt.want)
			}
		})
	}
}

// goOutput runs a go command and returns its trimmed standard output.
func goOutput(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(cmd.Args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// requiredLibc returns the modernc.org/libc version that
// modernc.org/sqlite@sqliteVersion requires, read from the output of
// go mod graph (one "module@version requirement@version" edge per line).
func requiredLibc(graph, sqliteVersion string) (string, error) {
	const libcPrefix = "modernc.org/libc@"
	from := "modernc.org/sqlite@" + sqliteVersion
	var found string
	for line := range strings.Lines(graph) {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != from || !strings.HasPrefix(fields[1], libcPrefix) {
			continue
		}
		v := strings.TrimPrefix(fields[1], libcPrefix)
		if v == "" {
			return "", fmt.Errorf("go mod graph: %s requires modernc.org/libc with no version", from)
		}
		if found != "" && found != v {
			return "", fmt.Errorf("go mod graph: %s requires modernc.org/libc at both %s and %s", from, found, v)
		}
		found = v
	}
	if found == "" {
		return "", fmt.Errorf("go mod graph: no modernc.org/libc requirement for %s", from)
	}
	return found, nil
}

// moduleVersion returns the version from the output of
// go list -m -f '{{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}'
// for module. A replaced module fails: the version go list reports is not
// the code that gets compiled, so the pin check would compare the wrong
// versions.
func moduleVersion(module, out string) (string, error) {
	if strings.Contains(out, " => ") {
		return "", fmt.Errorf("%s is replaced (%s): the pin check needs the unreplaced module", module, out)
	}
	if out == "" {
		return "", fmt.Errorf("go list -m %s: no version", module)
	}
	return out, nil
}
