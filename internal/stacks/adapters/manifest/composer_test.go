package manifest

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestComposerLockFixture(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.ComposerLock, string(readFixture(t, "basic-composer.lock")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantPackages(t, got, []stacks.Package{
		{Ecosystem: stacks.Packagist, Name: "monolog/monolog", Version: "3.5.0"},
		{Ecosystem: stacks.Packagist, Name: "psr/log", Version: "3.0.0"},
		{Ecosystem: stacks.Packagist, Name: "symfony/console", Version: "6.4.1"},
		{Ecosystem: stacks.Packagist, Name: "phpunit/phpunit", Version: "10.5.3"},
	})
}

func TestComposerLock(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
	}{
		{name: "empty packages", in: `{"packages":[]}`, want: []stacks.Package{}},
		{name: "no packages array", in: `{"packages-dev":[]}`, reason: stacks.ReasonUnknownFormat},
		{name: "no members", in: `{}`, reason: stacks.ReasonUnknownFormat},
		{name: "packages an object", in: `{"packages":{}}`, reason: stacks.ReasonUnknownFormat},
		{name: "packages-dev an object", in: `{"packages":[],"packages-dev":{}}`, reason: stacks.ReasonUnknownFormat},
		{
			name: "packages-dev null (composer update --no-dev)",
			in:   `{"packages":[{"name":"a/b","version":"1.0.0"}],"packages-dev":null}`,
			want: []stacks.Package{{Ecosystem: stacks.Packagist, Name: "a/b", Version: "1.0.0"}},
		},
		{name: "packages-dev a string", in: `{"packages":[],"packages-dev":"x"}`, reason: stacks.ReasonUnknownFormat},
		{name: "packages null", in: `{"packages":null}`, reason: stacks.ReasonUnknownFormat},
		{name: "entry not an object", in: `{"packages":["a/b"]}`, reason: stacks.ReasonUnknownFormat},
		{name: "name not a string", in: `{"packages":[{"name":1,"version":"1.0.0"}]}`, reason: stacks.ReasonUnknownFormat},
		{
			name: "entry without a version skipped",
			in:   `{"packages":[{"name":"a/b"},{"name":"c/d","version":"1.0.0"}]}`,
			want: []stacks.Package{{Ecosystem: stacks.Packagist, Name: "c/d", Version: "1.0.0"}},
		},
		{name: "top-level array", in: `[{"packages":[]}]`, reason: stacks.ReasonUnknownFormat},
		{name: "trailing content", in: `{"packages":[]}{}`, reason: stacks.ReasonInvalidJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.ComposerLock, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}

func TestComposerJSONFixture(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.ComposerJSON, string(readFixture(t, "basic-composer.json")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantPackages(t, got, []stacks.Package{
		{Ecosystem: stacks.Packagist, Name: "monolog/monolog", Version: "3.5", Guessed: true},
		{Ecosystem: stacks.Packagist, Name: "symfony/console", Version: "6.4.1"},
		{Ecosystem: stacks.Packagist, Name: "psr/log", Version: "2.0", Guessed: true},
		{Ecosystem: stacks.Packagist, Name: "acme/internal-lib", Version: "", Guessed: true},
		{Ecosystem: stacks.Packagist, Name: "guzzlehttp/guzzle", Version: "7.8.1"},
		{Ecosystem: stacks.Packagist, Name: "phpunit/phpunit", Version: "10.5", Guessed: true},
		{Ecosystem: stacks.Packagist, Name: "mockery/mockery", Version: "1.6", Guessed: true},
	})
}

func TestComposerJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
	}{
		{name: "empty", in: `{}`, want: []stacks.Package{}},
		{name: "platform packages only", in: `{"require":{"php":"^8.1","ext-json":"*","hhvm":"*"}}`, want: []stacks.Package{}},
		{name: "require an array", in: `{"require":[]}`, reason: stacks.ReasonUnknownFormat},
		{name: "constraint a number", in: `{"require":{"a/b":1}}`, reason: stacks.ReasonUnknownFormat},
		{name: "top-level array", in: `[]`, reason: stacks.ReasonUnknownFormat},
		{name: "trailing content", in: `{} 1`, reason: stacks.ReasonInvalidJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.ComposerJSON, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}
