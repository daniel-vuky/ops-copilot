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
	sqliteVersion := goOutput(t, exec.CommandContext(t.Context(),
		"go", "list", "-m", "-f", "{{.Version}}", "modernc.org/sqlite"))
	libcVersion := goOutput(t, exec.CommandContext(t.Context(),
		"go", "list", "-m", "-f", "{{.Version}}", "modernc.org/libc"))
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
