package cve

// Severity is a band of ADR 0001 §8, as ADR 0020 decision 7 applies it.
type Severity string

// The four bands.
const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
)

// Band returns the band of a CVSS base score (ADR 0001 §8): 9.0 or more
// critical, 7.0 or more high, 4.0 or more medium, else low.
func Band(score float64) Severity {
	switch {
	case score >= 9.0:
		return Critical
	case score >= 7.0:
		return High
	case score >= 4.0:
		return Medium
	}
	return Low
}

// Rank orders the bands: critical 4, high 3, medium 2, low 1, and 0 for
// any other value.
func (s Severity) Rank() int {
	switch s {
	case Critical:
		return 4
	case High:
		return 3
	case Medium:
		return 2
	case Low:
		return 1
	}
	return 0
}

// The vector types an advisory keeps (ADR 0020 decision 6).
const (
	VectorV3 = "CVSS_V3"
	VectorV4 = "CVSS_V4"
)

// AdvisoryScore returns an advisory's score for one package (ADR 0020
// decision 7): that of its first CVSS_V3 vector that sc scores, else of its
// first CVSS_V4 vector that scores, in the order of vs; else false.
func AdvisoryScore(vs []Vector, sc Scorer) (float64, bool) {
	for _, typ := range [...]string{VectorV3, VectorV4} {
		for _, v := range vs {
			if v.Type != typ {
				continue
			}
			if score, ok := sc.Score(v.Vector); ok {
				return score, true
			}
		}
	}
	return 0, false
}
