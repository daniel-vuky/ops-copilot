package stacks_test

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestNormalize(t *testing.T) {
	t.Parallel()

	cases := []struct {
		eco  stacks.Ecosystem
		name string
		want string
	}{
		{stacks.Packagist, "Symfony/Console", "symfony/console"},
		{stacks.Packagist, "vendor", "vendor"},
		{stacks.Packagist, "ÉCOLE/Pkg", "École/pkg"}, // ASCII letters only
		{stacks.PyPI, "Django_REST.framework", "django-rest-framework"},
		{stacks.PyPI, "a-_.b", "a-b"},
		{stacks.PyPI, "Pillow", "pillow"},
		{stacks.PyPI, "zope.interface", "zope-interface"},
		{stacks.PyPI, "vendor", "vendor"},
		{stacks.Npm, "@Scope/Pkg", "@Scope/Pkg"},
		{stacks.Go, "github.com/Foo/Bar", "github.com/Foo/Bar"},
		{stacks.Other, "PHP Runtime", "PHP Runtime"},
	}
	for _, tc := range cases {
		if got := stacks.Normalize(tc.eco, tc.name); got != tc.want {
			t.Errorf("Normalize(%q, %q) = %q, want %q", tc.eco, tc.name, got, tc.want)
		}
	}
}

func TestNormalizeVersion(t *testing.T) {
	t.Parallel()

	cases := []struct {
		eco     stacks.Ecosystem
		version string
		want    string
	}{
		{stacks.Go, "v1.2.3", "1.2.3"},
		{stacks.Go, "1.2.3", "1.2.3"},
		{stacks.Go, "vv1.2.3", "vv1.2.3"},
		{stacks.Go, "v", "v"},
		{stacks.Go, "version", "version"},
		{stacks.Packagist, "v2.0.1", "2.0.1"},
		{stacks.Packagist, "V2.0.1", "V2.0.1"},
		{stacks.Npm, "v1.0.0", "v1.0.0"},
		{stacks.PyPI, "v1.0", "v1.0"},
		{stacks.Other, "v8.2", "v8.2"},
		{stacks.Go, "", ""},
	}
	for _, tc := range cases {
		if got := stacks.NormalizeVersion(tc.eco, tc.version); got != tc.want {
			t.Errorf("NormalizeVersion(%q, %q) = %q, want %q", tc.eco, tc.version, got, tc.want)
		}
	}
}
