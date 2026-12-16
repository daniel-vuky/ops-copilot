package cve_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

func TestValidID(t *testing.T) {
	good := []string{"GHSA-abcd-1234-wxyz", "CVE-2026-12345", "GO-2026-0001", "PYSEC-2026.1", "a", "x:y_z.1", "A" + strings.Repeat("b", 127)}
	bad := []string{"", "-GHSA", ".a", "_a", "a b", "a/b", "a\x00", "\u00e9", "A" + strings.Repeat("b", 128), "a\n"}
	for _, id := range good {
		if !cve.ValidID(id) {
			t.Errorf("ValidID(%q) = false, want true", id)
		}
	}
	for _, id := range bad {
		if cve.ValidID(id) {
			t.Errorf("ValidID(%q) = true, want false", id)
		}
	}
}

func TestCVEIDs(t *testing.T) {
	cases := []struct {
		name     string
		advisory string
		aliases  []string
		want     []string
	}{
		{"advisory id first, lower-case alias upper-cased",
			"CVE-2026-1111", []string{"GHSA-x", "cve-2026-2222"}, []string{"CVE-2026-1111", "CVE-2026-2222"}},
		{"advisory id not CVE-shaped",
			"GHSA-x", []string{"CVE-2026-1111"}, []string{"CVE-2026-1111"}},
		{"too few or too many digits",
			"GO-1", []string{"CVE-2026-1", "CVE-2026-123", "CVE-2026-12345678", "CVE-26-1234", "CVE-2026-1234x", "xCVE-2026-1234"}, []string{}},
		{"seven digits",
			"GO-1", []string{"CVE-2026-1234567"}, []string{"CVE-2026-1234567"}},
		{"duplicates once",
			"cve-2026-1111", []string{"CVE-2026-1111", "CVE-2026-2222", "cve-2026-2222"}, []string{"CVE-2026-1111", "CVE-2026-2222"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := cve.CVEIDs(c.advisory, c.aliases); !slices.Equal(got, c.want) {
				t.Errorf("CVEIDs = %q, want %q", got, c.want)
			}
		})
	}

	t.Run("25 aliases keep 20", func(t *testing.T) {
		var aliases, want []string
		for i := range 25 {
			aliases = append(aliases, fmt.Sprintf("CVE-2026-%04d", 1000+i))
		}
		want = append([]string{"CVE-2025-9999"}, aliases[:19]...)
		got := cve.CVEIDs("CVE-2025-9999", aliases)
		if !slices.Equal(got, want) {
			t.Errorf("CVEIDs = %q, want %q", got, want)
		}
	})
}

func TestCleanSummary(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"kept", "A flaw in x.", 300, "A flaw in x."},
		{"Cc, Cf, Zl and Zp removed", "a\x00b\nc\u202ed\u2028e\u2029f\u00ad", 300, "abcdef"},
		{"space kept", "a b\u00a0c", 300, "a b\u00a0c"},
		{"exactly max", "abcde", 5, "abcde"},
		{"cut at max", "abcdef", 5, "abcde…"},
		{"cut at a rune boundary", "abcdé", 5, "abcd…"},
		{"removal before cut", "ab\x01cdef", 5, "abcde…"},
		{"invalid UTF-8 becomes U+FFFD", "a\xffb", 300, "a\ufffdb"},
		{"empty", "", 300, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := cve.CleanSummary(c.in, c.max); got != c.want {
				t.Errorf("CleanSummary(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
			}
		})
	}
}
