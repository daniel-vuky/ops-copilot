package cvss

import (
	"math"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// scoreCase is one vector and the base score and band it must give.
type scoreCase struct {
	name   string
	vector string
	score  float64
	band   cve.Severity
}

// bandCases hold, for each of v3.0, v3.1 and v4.0, one real vector per
// band (ADR 0020 decisions 7 and 23). The vectors and scores are copied
// from go-cvss v0.6.4's own FIRST-derived test tables
// ({30,31,40}/*_test.go), with these exceptions:
//   - the v3.1 9.8 vector is a common textbook vector; go-cvss's 30/
//     table has the same metrics under CVSS:3.0/ as CVE-2020-2931;
//   - the two low v3 vectors are FIRST's SSLv3 POODLE example
//     (CVE-2014-3566, 3.1 under both v3.0 and v3.1), as those tables hold
//     no low v3 vector;
//   - the three "cut" vectors score exactly 9.0, 7.0 and 4.0, so their
//     band depends on float equality with go-cvss's rounding
//     (hand-checked against the v3.1 formulas: 8.9305, 6.9215 and 3.9276
//     before rounding up).
var bandCases = []scoreCase{
	{"v3.0 critical CVE-2020-2931", "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 9.8, cve.Critical},
	{"v3.0 high all-defined", "CVSS:3.0/AV:A/AC:H/PR:L/UI:N/S:C/C:H/I:L/A:L/E:F/RL:U/RC:R/CR:H/IR:M/AR:L/MAV:N/MAC:L/MPR:N/MUI:N/MS:C/MC:H/MI:H/MA:H", 7.1, cve.High},
	{"v3.0 medium CVE-2021-4131", "CVSS:3.0/AV:N/AC:L/PR:N/UI:R/S:U/C:N/I:H/A:N", 6.5, cve.Medium},
	{"v3.0 low CVE-2014-3566", "CVSS:3.0/AV:N/AC:H/PR:N/UI:R/S:U/C:L/I:N/A:N", 3.1, cve.Low},

	{"v3.1 critical CVE-2021-44228", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", 10.0, cve.Critical},
	{"v3.1 critical", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", 9.8, cve.Critical},
	{"v3.1 high CVE-2020-14144", "CVSS:3.1/AV:N/AC:L/PR:H/UI:N/S:U/C:H/I:H/A:H", 7.2, cve.High},
	{"v3.1 medium CVE-2021-28378", "CVSS:3.1/AV:N/AC:L/PR:L/UI:R/S:C/C:L/I:L/A:N", 5.4, cve.Medium},
	{"v3.1 low CVE-2014-3566", "CVSS:3.1/AV:N/AC:H/PR:N/UI:R/S:U/C:L/I:N/A:N", 3.1, cve.Low},
	{"v3.1 critical cut 9.0", "CVSS:3.1/AV:N/AC:H/PR:N/UI:N/S:C/C:H/I:H/A:H", 9.0, cve.Critical},
	{"v3.1 high cut 7.0", "CVSS:3.1/AV:L/AC:H/PR:L/UI:N/S:U/C:H/I:H/A:H", 7.0, cve.High},
	{"v3.1 medium cut 4.0", "CVSS:3.1/AV:L/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N", 4.0, cve.Medium},

	{"v4.0 critical full-impact", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H", 10.0, cve.Critical},
	{"v4.0 critical full-system", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", 9.3, cve.Critical},
	{"v4.0 high no-system-full-subsequent", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:N/VI:N/VA:N/SC:H/SI:H/SA:H", 7.9, cve.High},
	{"v4.0 medium clement-b", "CVSS:4.0/AV:L/AC:L/AT:N/PR:L/UI:P/VC:N/VI:H/VA:H/SC:N/SI:L/SA:L", 5.2, cve.Medium},
	{"v4.0 low smol", "CVSS:4.0/AV:P/AC:H/AT:P/PR:H/UI:A/VC:L/VI:N/VA:N/SC:N/SI:N/SA:N", 1.0, cve.Low},
	{"v4.0 low no-impact", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:N/VI:N/VA:N/SC:N/SI:N/SA:N", 0.0, cve.Low},
}

// v4WithExtras pairs a v4 vector carrying threat, environmental or
// supplemental metrics with its 11 base metrics alone and their base
// score. go-cvss's tables score the full vectors 9.1, 9.8, 4.7 and 5.4;
// ADR 0020 decision 7 scores only the base metrics.
var v4WithExtras = []struct {
	name string
	full string
	base string
	want float64
}{
	{
		"with threat E:U",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H/E:U",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H",
		10.0,
	},
	{
		"with environmental",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H/MVI:L/MSA:S",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H",
		10.0,
	},
	{
		"clement-bte",
		"CVSS:4.0/AV:L/AC:L/AT:N/PR:L/UI:P/VC:N/VI:H/VA:H/SC:N/SI:L/SA:L/E:P/CR:H/IR:M/AR:H/MAV:A/MAT:P/MPR:N/MVI:H/MVA:N/MSI:H/MSA:N/S:N/V:C/U:Amber",
		"CVSS:4.0/AV:L/AC:L/AT:N/PR:L/UI:P/VC:N/VI:H/VA:H/SC:N/SI:L/SA:L",
		5.2,
	},
	{
		"issue-292-case-2",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:N/VI:N/VA:N/SC:N/SI:N/SA:N/E:X/CR:H/IR:M/AR:L/MAV:P/MAC:H/MAT:X/MPR:N/MUI:P/MVC:N/MVI:H/MVA:N/MSC:N/MSI:X/MSA:S/S:P/AU:X/R:A/V:X/RE:M/U:Amber",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:N/VI:N/VA:N/SC:N/SI:N/SA:N",
		0.0,
	},
	{
		// Only the 11 base metrics are read: a malformed tail is ignored,
		// not refused (ADR 0020 decision 7).
		"malformed tail",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H/E:Z",
		"CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H",
		10.0,
	},
}

// v4Pad returns a v4 vector of exactly n bytes: the full-impact base
// metrics, a slash and filler in the part that is not scored.
func v4Pad(n int) string {
	const base = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H/"
	return base + strings.Repeat("x", n-len(base))
}

// refused are vectors Score must refuse (ADR 0020 decision 7).
var refused = []struct {
	name   string
	vector string
}{
	{"empty", ""},
	{"257 bytes", v4Pad(maxVectorBytes + 1)},
	{"CVSS 2.0 prefix", "CVSS:2.0/AV:N/AC:L/Au:N/C:P/I:P/A:P"},
	{"CVSS v2 without prefix", "AV:N/AC:L/Au:N/C:P/I:P/A:P"},
	{"prefix without slash", "CVSS:3.1"},
	{"prefix only", "CVSS:3.1/"},
	{"lower-case prefix", "cvss:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
	{"leading space", " CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
	{"v3.1 missing A", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H"},
	{"v3.0 missing S", "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/C:H/I:H/A:H"},
	{"v3.1 bad value", "CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:InVaLiD/C:N/I:H/A:N"},
	{"v3.0 bad value", "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:Q"},
	{"v3.1 duplicate metric", "CVSS:3.1/AV:N/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
	{"v4.0 missing VA", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:N/VI:L/SC:N/SI:N/SA:N"},
	{"v4.0 missing SA", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H"},
	{"v4.0 missing SA with threat", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/E:A"},
	{"v4.0 bad value", "CVSS:4.0/AV:F/AC:L/AT:N/PR:N/UI:N/VC:N/VI:L/VA:N/SC:N/SI:N/SA:N"},
	{"v4.0 lower-case metric", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/ui:N/VC:N/VI:L/VA:N/SC:N/SI:N/SA:N"},
	{"v4.0 base out of order", "CVSS:4.0/AC:L/AV:N/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H"},
	{"v4.0 prefix only", "CVSS:4.0/"},
	{"v4.0 under the v3.1 prefix", "CVSS:3.1/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H"},
	{"v3.1 under the v4.0 prefix", "CVSS:4.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"},
	{"garbage", "not a vector at all"},
	{"garbage after prefix", "CVSS:3.1/\x00\xff/::///"},
	{"slashes", "CVSS:4.0///////////////"},
}

func TestScoreBands(t *testing.T) {
	t.Parallel()

	for _, tc := range bandCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := Scorer{}.Score(tc.vector)
			if !ok {
				t.Fatalf("Score(%q) = false, want %v", tc.vector, tc.score)
			}
			if got != tc.score {
				t.Errorf("Score(%q) = %v, want %v", tc.vector, got, tc.score)
			}
			if b := cve.Band(got); b != tc.band {
				t.Errorf("Band(%v) = %q, want %q", got, b, tc.band)
			}
		})
	}
}

// TestScoreBandsCovered checks bandCases hold every band for every version.
func TestScoreBandsCovered(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}
	for _, tc := range bandCases {
		seen[tc.vector[:len("CVSS:3.0/")]+string(tc.band)] = true
	}
	for _, p := range []string{"CVSS:3.0/", "CVSS:3.1/", "CVSS:4.0/"} {
		for _, b := range []cve.Severity{cve.Critical, cve.High, cve.Medium, cve.Low} {
			if !seen[p+string(b)] {
				t.Errorf("no %s case for %s", b, p)
			}
		}
	}
}

func TestScoreV4BaseOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range v4WithExtras {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			full, okFull := Scorer{}.Score(tc.full)
			base, okBase := Scorer{}.Score(tc.base)
			if !okFull || !okBase {
				t.Fatalf("Score: full %v, base %v; want both true", okFull, okBase)
			}
			if full != tc.want || base != tc.want {
				t.Errorf("Score(full) = %v, Score(base) = %v; want %v", full, base, tc.want)
			}
		})
	}
}

// TestScoreLength checks the 256-byte bound (ADR 0020 decision 7): 256
// bytes are scored, 257 are not.
func TestScoreLength(t *testing.T) {
	t.Parallel()

	at := v4Pad(maxVectorBytes)
	if len(at) != 256 {
		t.Fatalf("len = %d, want 256", len(at))
	}
	if got, ok := (Scorer{}).Score(at); !ok || got != 10.0 {
		t.Errorf("Score(256 bytes) = %v, %v; want 10, true", got, ok)
	}
	if got, ok := (Scorer{}).Score(v4Pad(maxVectorBytes + 1)); ok {
		t.Errorf("Score(257 bytes) = %v, true; want false", got)
	}
}

func TestScoreRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := (Scorer{}).Score(tc.vector); ok || got != 0 {
				t.Errorf("Score(%q) = %v, %v; want 0, false", tc.vector, got, ok)
			}
		})
	}
}

// TestScoreThroughPort checks AdvisoryScore with the real scorer: the first
// v3 vector that scores wins over a v4 one, and a refused v3 one is passed
// over.
func TestScoreThroughPort(t *testing.T) {
	t.Parallel()

	var sc cve.Scorer = Scorer{}
	vs := []cve.Vector{
		{Type: cve.VectorV4, Vector: "CVSS:4.0/AV:P/AC:H/AT:P/PR:H/UI:A/VC:L/VI:N/VA:N/SC:N/SI:N/SA:N"},
		{Type: cve.VectorV3, Vector: "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H"},
		{Type: cve.VectorV3, Vector: "CVSS:3.1/AV:N/AC:L/PR:L/UI:R/S:C/C:L/I:L/A:N"},
	}
	if got, ok := cve.AdvisoryScore(vs, sc); !ok || got != 5.4 {
		t.Errorf("AdvisoryScore = %v, %v; want 5.4, true", got, ok)
	}
}

// TestGuardRecovers checks that a panic inside go-cvss gives false (ADR
// 0020 decision 7).
func TestGuardRecovers(t *testing.T) {
	t.Parallel()

	got, ok := guard(func() (float64, bool) { panic("x") })
	if ok || got != 0 {
		t.Errorf("guard(panic) = %v, %v; want 0, false", got, ok)
	}
	if got, ok := guard(func() (float64, bool) { return 5.4, true }); !ok || got != 5.4 {
		t.Errorf("guard(5.4) = %v, %v; want 5.4, true", got, ok)
	}
}

// FuzzScore checks that Score never panics and that whatever it accepts
// is a bounded vector with a known prefix and a score in [0, 10].
func FuzzScore(f *testing.F) {
	for _, tc := range bandCases {
		f.Add(tc.vector)
	}
	for _, tc := range v4WithExtras {
		f.Add(tc.full)
	}
	for _, tc := range refused {
		f.Add(tc.vector)
	}
	f.Fuzz(func(t *testing.T, v string) {
		got, ok := Scorer{}.Score(v)
		if !ok {
			if got != 0 {
				t.Fatalf("Score(%q) = %v, false; want 0", v, got)
			}
			return
		}
		if len(v) > maxVectorBytes {
			t.Fatalf("Score accepted %d bytes", len(v))
		}
		if !strings.HasPrefix(v, "CVSS:3.0/") && !strings.HasPrefix(v, "CVSS:3.1/") && !strings.HasPrefix(v, "CVSS:4.0/") {
			t.Fatalf("Score accepted %q", v)
		}
		if math.IsNaN(got) || got < 0 || got > 10 {
			t.Fatalf("Score(%q) = %v", v, got)
		}
	})
}
