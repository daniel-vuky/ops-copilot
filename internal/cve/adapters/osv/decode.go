package osv

import (
	"encoding/json"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// What one advisory keeps (ADR 0020 decision 6).
const (
	maxAliases     = 50
	maxVectors     = 16
	maxVectorBytes = 256
	maxFixed       = 20
	maxFixedBytes  = 128
)

// record is the part of an OSV record a scan reads; encoding/json skips
// every other member. withdrawnRaw is kept raw so any non-empty value
// counts, whatever its JSON type.
type record struct {
	ID           string          `json:"id"`
	Summary      string          `json:"summary"`
	Aliases      []string        `json:"aliases"`
	WithdrawnRaw json.RawMessage `json:"withdrawn"`
	Severity     []severity      `json:"severity"`
	Affected     []affected      `json:"affected"`
}

type severity struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

type affected struct {
	Package struct {
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
	} `json:"package"`
	Severity []severity `json:"severity"`
	Ranges   []struct {
		Type   string `json:"type"`
		Events []struct {
			Fixed string `json:"fixed"`
		} `json:"events"`
	} `json:"ranges"`
}

// withdrawn reports whether the record carries a withdrawn value other
// than null or "".
func (r record) withdrawn() bool {
	w := string(r.WithdrawnRaw)
	return w != "" && w != "null" && w != `""`
}

// keep returns what a scan keeps of r (ADR 0020 decision 6): its id, its
// cleaned summary, its first 50 valid aliases, and for each of pkgs the
// CVSS vectors (top-level first, then the matching affected entries') and
// the fixed events of the matching affected entries' SEMVER and ECOSYSTEM
// ranges. r's own id is the caller's to check.
func keep(r record, pkgs []cve.PackageKey) cve.Advisory {
	a := cve.Advisory{
		ID:       r.ID,
		Summary:  cve.CleanSummary(r.Summary, cve.MaxSummaryBytes),
		Packages: make(map[cve.PackageKey]cve.PackageDetail, len(pkgs)),
	}
	for _, id := range r.Aliases {
		if len(a.Aliases) == maxAliases {
			break
		}
		if cve.ValidID(id) {
			a.Aliases = append(a.Aliases, id)
		}
	}
	for _, k := range pkgs {
		var d cve.PackageDetail
		d.Vectors = appendVectors(d.Vectors, r.Severity)
		want := stacks.Normalize(k.Ecosystem, k.Name)
		for _, af := range r.Affected {
			if af.Package.Ecosystem != string(k.Ecosystem) || stacks.Normalize(k.Ecosystem, af.Package.Name) != want {
				continue
			}
			d.Vectors = appendVectors(d.Vectors, af.Severity)
			for _, rg := range af.Ranges {
				if rg.Type != "SEMVER" && rg.Type != "ECOSYSTEM" {
					continue
				}
				for _, ev := range rg.Events {
					if len(d.Fixed) < maxFixed && validFixed(ev.Fixed) {
						d.Fixed = append(d.Fixed, ev.Fixed)
					}
				}
			}
		}
		a.Packages[k] = d
	}
	return a
}

// appendVectors appends to vs the CVSS_V3 and CVSS_V4 entries of ss of 1
// to maxVectorBytes bytes, up to maxVectors in all.
func appendVectors(vs []cve.Vector, ss []severity) []cve.Vector {
	for _, s := range ss {
		if len(vs) == maxVectors {
			break
		}
		if (s.Type == cve.VectorV3 || s.Type == cve.VectorV4) && s.Score != "" && len(s.Score) <= maxVectorBytes {
			vs = append(vs, cve.Vector{Type: s.Type, Vector: s.Score})
		}
	}
	return vs
}

// validFixed reports whether v is 1 to maxFixedBytes bytes of printable
// ASCII (0x21-0x7E).
func validFixed(v string) bool {
	if v == "" || len(v) > maxFixedBytes {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return false
		}
	}
	return true
}
