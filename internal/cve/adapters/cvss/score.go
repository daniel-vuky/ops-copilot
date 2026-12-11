package cvss

import (
	"math"
	"strings"

	gocvss30 "github.com/pandatix/go-cvss/30"
	gocvss31 "github.com/pandatix/go-cvss/31"
	gocvss40 "github.com/pandatix/go-cvss/40"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// MaxVectorBytes is the longest vector Score reads (ADR 0020 decision 7).
const MaxVectorBytes = 256

// The vector prefixes Score accepts (ADR 0020 decision 7).
const (
	prefixV30 = "CVSS:3.0/"
	prefixV31 = "CVSS:3.1/"
	prefixV40 = "CVSS:4.0/"
)

// v4BaseMetrics is the number of CVSS v4.0 base metrics: AV, AC, AT, PR,
// UI, VC, VI, VA, SC, SI and SA.
const v4BaseMetrics = 11

// Scorer is the cve.Scorer of ADR 0020 decision 7. Its zero value is ready
// to use and it is safe for concurrent use.
type Scorer struct{}

var _ cve.Scorer = Scorer{}

// Score returns the CVSS base score of vector, or false when the vector is
// longer than MaxVectorBytes, does not start with CVSS:3.0/, CVSS:3.1/ or
// CVSS:4.0/, does not parse, or makes go-cvss panic. A v3 vector is parsed
// whole and scored by BaseScore; a v4 vector keeps only its leading 11
// base metrics, which must come first and in the specification's order,
// so its threat, environmental and supplemental metrics never change the
// score and are not read.
func (Scorer) Score(vector string) (score float64, ok bool) {
	defer func() {
		if recover() != nil {
			score, ok = 0, false
		}
	}()

	if len(vector) > MaxVectorBytes {
		return 0, false
	}
	switch {
	case strings.HasPrefix(vector, prefixV30):
		v, err := gocvss30.ParseVector(vector)
		if err != nil {
			return 0, false
		}
		score = v.BaseScore()
	case strings.HasPrefix(vector, prefixV31):
		v, err := gocvss31.ParseVector(vector)
		if err != nil {
			return 0, false
		}
		score = v.BaseScore()
	case strings.HasPrefix(vector, prefixV40):
		v, err := gocvss40.ParseVector(v4Base(vector))
		if err != nil {
			return 0, false
		}
		score = v.Score()
	default:
		return 0, false
	}
	if math.IsNaN(score) || score < 0 || score > 10 {
		return 0, false
	}
	return score, true
}

// v4Base returns the CVSS:4.0/ prefix and the first 11 metrics of vector,
// which starts with that prefix: everything before the slash that would
// start a 12th metric. go-cvss then checks that they are exactly the base
// metrics, in order, with valid values.
func v4Base(vector string) string {
	n := 0
	for i := len(prefixV40); i < len(vector); i++ {
		if vector[i] != '/' {
			continue
		}
		n++
		if n == v4BaseMetrics {
			return vector[:i]
		}
	}
	return vector
}
