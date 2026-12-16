package cve_test

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

func TestCompareVersions(t *testing.T) {
	long := strings.Repeat("9", 40)
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2", "1.2.0", 0},
		{"1.2.3", "1.2", 1},
		{"v1.2.3", "1.2.3", 0},
		{"2.4.6", "2.4.6-p9", -1},
		{"1.0.0-rc1", "1.0.0", -1},
		{"1.0.0-alpha", "1.0.0-beta", -1},
		{"1.0.post1", "1.0", 1},
		{"1.0+build", "1.0", 0},
		{"10.0", "9.9", 1},
		{long, "1" + strings.Repeat("0", 39), 1},
		{long, "1" + strings.Repeat("0", 40), -1},
		{"0" + long, long, 0},
		{"1.0.0-rc2", "1.0.0-rc10", -1},
		{"1.0-patch1", "1.0", 1},
		{"1.0_pl2", "1.0", 1},
		{"1.0-pre1", "1.0", -1},
		{"1.0-post", "1.0", -1},
		{"1.0-p9", "1.0-rc1", 1},
		{"1.0-p2", "1.0-p10", -1},
		{"1.2.0", "1.10.0", -1},
		{"", "0", 0},
		{"1.0.0", "1.0.0", 0},
	}
	for _, c := range cases {
		if got := cve.CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
		if got := cve.CompareVersions(c.b, c.a); got != -c.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}
