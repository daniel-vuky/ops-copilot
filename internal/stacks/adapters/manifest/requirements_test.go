package manifest

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// pyPkg returns a PyPI package.
func pyPkg(name, version string, guessed bool) stacks.Package {
	return stacks.Package{Ecosystem: stacks.PyPI, Name: name, Version: version, Guessed: guessed}
}

func TestRequirementsFixture(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.Requirements, string(readFixture(t, "basic-requirements.txt")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantPackages(t, got, []stacks.Package{
		pyPkg("django", "4.2.7", false),
		pyPkg("requests", "2.31", true),
		pyPkg("flask", "", true),
		pyPkg("uvicorn", "0.23.2", false),
		pyPkg("pillow", "10.1.0", false),
		pyPkg("numpy", "1.24", true),
		pyPkg("sqlalchemy", "2.0.23", true),
		pyPkg("typing-extensions", "4.8.0", false),
		pyPkg("pydantic", "1.10", true),
	})
}

func TestRequirements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
		line   int
	}{
		{name: "exact", in: "Django==4.2.7\n", want: []stacks.Package{pyPkg("django", "4.2.7", false)}},
		{name: "arbitrary equality", in: "a===1.0\n", want: []stacks.Package{pyPkg("a", "1.0", false)}},
		{name: "range", in: "requests>=2.31\n", want: []stacks.Package{pyPkg("requests", "2.31", true)}},
		{name: "bare name", in: "flask\n", want: []stacks.Package{pyPkg("flask", "", true)}},
		{name: "upper bound only", in: "a<2\n", want: []stacks.Package{pyPkg("a", "", true)}},
		{name: "wildcard equality", in: "a==1.0.*\n", want: []stacks.Package{pyPkg("a", "1.0.0", true)}},
		{
			name: "extras and markers dropped",
			in:   "uvicorn[standard]==0.23.2; python_version >= \"3.8\"\n",
			want: []stacks.Package{pyPkg("uvicorn", "0.23.2", false)},
		},
		{
			name: "extras with blanks, marker without a blank",
			in:   "a [x, y] >= 1.0 ;sys_platform == 'linux'\n",
			want: []stacks.Package{pyPkg("a", "1.0", true)},
		},
		{name: "parenthesised specifier", in: "a (>=1.0, <2)\n", want: []stacks.Package{pyPkg("a", "1.0", true)}},
		{
			name: "--hash dropped",
			in:   "a==1.0 --hash=sha256:0123 --hash sha256:4567\n",
			want: []stacks.Package{pyPkg("a", "1.0", false)},
		},
		{
			name: "continuation joined",
			in:   "a\\\n==1.0 \\\n  --hash=sha256:0123\nb==2.0\n",
			want: []stacks.Package{pyPkg("a", "1.0", false), pyPkg("b", "2.0", false)},
		},
		{
			name: "continuation at the end of input",
			in:   "a==1.0 \\",
			want: []stacks.Package{pyPkg("a", "1.0", false)},
		},
		{
			name: "a comment ending in a backslash is not continued",
			in:   "# c \\\na==1.0\n",
			want: []stacks.Package{pyPkg("a", "1.0", false)},
		},
		{
			name: "comments",
			in:   "# c\n  # c\na==1.0 # c\nb==2.0\t# c\n",
			want: []stacks.Package{pyPkg("a", "1.0", false), pyPkg("b", "2.0", false)},
		},
		{
			name: "options skipped",
			in: "-r other.txt\n--requirement other.txt\n-c c.txt\n-e git+https://example.test/e.git#egg=e\n" +
				"--index-url https://pypi.example.test/simple\n-i https://pypi.example.test/simple\n" +
				"--extra-index-url https://pypi.example.test/x\n--find-links ./wheels\n--pre\n--prefer-binary\n",
			want: []stacks.Package{},
		},
		{
			name: "URL and path requirements skipped",
			in: "https://example.test/p-1.0.tar.gz\ngit+https://example.test/g.git#egg=g\n./local\n../up\n" +
				"/abs/p\n~/home/p\nwheels/p-1.0-py3-none-any.whl\np-1.0.tar.gz\nC:\\p\\q\n" +
				"mylib @ https://example.test/mylib-1.0.whl\nother[x]@ file:///p\nthird@git+https://example.test/t\n",
			want: []stacks.Package{},
		},
		{
			name: "PEP 503 names collapse",
			in:   "Typing_Extensions==4.8.0\ntyping.extensions==4.8.0\n",
			want: []stacks.Package{pyPkg("typing-extensions", "4.8.0", false)},
		},
		{name: "blank file", in: "\n  \n\t\n", want: []stacks.Package{}},
		{name: "empty file", in: "", want: []stacks.Package{}},
		{name: "not a requirement", in: "a==1.0\nthis is not a requirement!\n", reason: stacks.ReasonUnknownFormat, line: 2},
		{name: "version without an operator", in: "requests 2.31\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "caret", in: "requests^2.31\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "tilde", in: "requests~2.31\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "single =", in: "requests=2.31\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "empty clause", in: "a>=1,,<2\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "operator without a version", in: "a>=\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "two versions in a clause", in: "a>=1 2\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "or", in: "a>=1 || <2\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "unclosed extras", in: "a[x==1.0\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "unclosed parenthesis", in: "a (>=1.0\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "# without a blank before it", in: "b==2.0#c\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "starts with a quote", in: "'a'==1.0\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "name ending in a dot", in: "a.==1.0\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{
			name:   "the line number of a joined line is its first",
			in:     "a==1.0\nb \\\n2.0\n",
			reason: stacks.ReasonUnknownFormat, line: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.Requirements, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				wantLine(t, err, tt.line)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}

func TestRequirementsJoinedLineBound(t *testing.T) {
	t.Parallel()

	half := strings.Repeat("a", 40<<10)
	_, err := parse(stacks.Requirements, "b==1.0\n"+half+"\\\n"+half+"==1.0\n")
	wantReason(t, err, stacks.ReasonLineTooLong)
	wantLine(t, err, 2)

	// Many short continued lines add up too.
	_, err = parse(stacks.Requirements, "a==1.0 "+strings.Repeat("\\\n ", 70<<10)+"\n")
	wantReason(t, err, stacks.ReasonLineTooLong)
	wantLine(t, err, 1)
}

func TestRequirementsUTF16(t *testing.T) {
	t.Parallel()

	// "a==1.0\r\n" in UTF-16 LE with its BOM, as PowerShell writes it.
	_, err := parse(stacks.Requirements, "\xff\xfea\x00=\x00=\x001\x00.\x000\x00\r\x00\n\x00")
	wantReason(t, err, stacks.ReasonNotUTF8)
}

func FuzzRequirements(f *testing.F) {
	f.Add(readFixture(f, "basic-requirements.txt"))
	f.Add([]byte("a [x] (>= 1.0, != 1.5) ; python_version < '3' \\\n --hash=sha256:0\n"))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.Requirements, data) })
}
