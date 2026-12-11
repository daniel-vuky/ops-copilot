package cve_test

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

func TestBand(t *testing.T) {
	cases := []struct {
		score float64
		want  cve.Severity
	}{
		{10, cve.Critical},
		{9.0, cve.Critical},
		{8.9, cve.High},
		{7.0, cve.High},
		{6.9, cve.Medium},
		{4.0, cve.Medium},
		{3.9, cve.Low},
		{0, cve.Low},
	}
	for _, c := range cases {
		if got := cve.Band(c.score); got != c.want {
			t.Errorf("Band(%v) = %q, want %q", c.score, got, c.want)
		}
	}
}

func TestSeverityRank(t *testing.T) {
	cases := map[cve.Severity]int{cve.Critical: 4, cve.High: 3, cve.Medium: 2, cve.Low: 1, "bad": 0, "": 0}
	for s, want := range cases {
		if got := s.Rank(); got != want {
			t.Errorf("%q.Rank() = %d, want %d", s, got, want)
		}
	}
}

// fakeScorer scores the vectors in its map and no other.
type fakeScorer map[string]float64

func (f fakeScorer) Score(v string) (float64, bool) {
	s, ok := f[v]
	return s, ok
}

func TestAdvisoryScore(t *testing.T) {
	sc := fakeScorer{"v3a": 5.0, "v3b": 7.5, "v4a": 9.1, "v4b": 2.0}
	cases := []struct {
		name   string
		vs     []cve.Vector
		want   float64
		wantOK bool
	}{
		{"v3 before v4 even when v4 is first",
			[]cve.Vector{{Type: "CVSS_V4", Vector: "v4a"}, {Type: "CVSS_V3", Vector: "v3a"}}, 5.0, true},
		{"unscorable v3 falls through to the next v3",
			[]cve.Vector{{Type: "CVSS_V3", Vector: "bad"}, {Type: "CVSS_V4", Vector: "v4a"}, {Type: "CVSS_V3", Vector: "v3b"}}, 7.5, true},
		{"no v3 scores: first v4 that scores",
			[]cve.Vector{{Type: "CVSS_V3", Vector: "bad"}, {Type: "CVSS_V4", Vector: "bad"}, {Type: "CVSS_V4", Vector: "v4b"}}, 2.0, true},
		{"a vector of another type is never scored",
			[]cve.Vector{{Type: "CVSS_V2", Vector: "v3a"}}, 0, false},
		{"none scores", []cve.Vector{{Type: "CVSS_V3", Vector: "bad"}}, 0, false},
		{"no vectors", nil, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := cve.AdvisoryScore(c.vs, sc)
			if got != c.want || ok != c.wantOK {
				t.Errorf("AdvisoryScore = %v, %v; want %v, %v", got, ok, c.want, c.wantOK)
			}
		})
	}
}
