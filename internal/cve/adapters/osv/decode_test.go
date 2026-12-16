package osv

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

const (
	v3Top    = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"
	v4Top    = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
	v3Django = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:N"
)

// serveFile answers every request with testdata/name as JSON.
func serveFile(t *testing.T, name string) *Client {
	t.Helper()
	body, err := fs.ReadFile(os.DirFS("testdata"), name)
	if err != nil {
		t.Fatal(err)
	}
	c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	return c
}

func TestGetKeepsPerPackage(t *testing.T) {
	c := serveFile(t, "ghsa-django.json")
	django := cve.PackageKey{Ecosystem: stacks.PyPI, Name: "django"}
	flask := cve.PackageKey{Ecosystem: stacks.PyPI, Name: "flask"}
	leftPad := cve.PackageKey{Ecosystem: stacks.Npm, Name: "left-pad"}
	a, ok, err := c.Get(context.Background(), "GHSA-aaaa-bbbb-cccc", []cve.PackageKey{django, flask, leftPad})
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	top := []cve.Vector{{Type: cve.VectorV3, Vector: v3Top}, {Type: cve.VectorV4, Vector: v4Top}}
	want := cve.Advisory{
		ID:      "GHSA-aaaa-bbbb-cccc",
		Summary: "Synthetic SQL injection in the query builder",
		Aliases: []string{"CVE-2026-11111", "PYSEC-2026-1"},
		Packages: map[cve.PackageKey]cve.PackageDetail{
			django: {
				Vectors: append(append([]cve.Vector(nil), top...), cve.Vector{Type: cve.VectorV3, Vector: v3Django}),
				Fixed:   []string{"4.2.1", "3.2.19", "5.0.1"},
			},
			flask:   {Vectors: top, Fixed: []string{"2.3.3"}},
			leftPad: {Vectors: top},
		},
	}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("Get =\n%+v\nwant\n%+v", a, want)
	}
}

func TestGetWithdrawnFixture(t *testing.T) {
	c := serveFile(t, "ghsa-withdrawn.json")
	a, ok, err := c.Get(context.Background(), "GHSA-wwww-xxxx-yyyy", []cve.PackageKey{{Ecosystem: stacks.Npm, Name: "left-pad"}})
	if err != nil || ok || !reflect.DeepEqual(a, cve.Advisory{}) {
		t.Fatalf("Get = %+v, %v, %v; want zero, false, nil", a, ok, err)
	}
}

func decodeRecord(t *testing.T, v any) record {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

type jsonSev struct {
	Type  string `json:"type"`
	Score string `json:"score"`
}

func sevs(typ string, n int, tag string) []jsonSev {
	out := make([]jsonSev, n)
	for i := range out {
		out[i] = jsonSev{Type: typ, Score: fmt.Sprintf("CVSS:3.1/%s%d", tag, i)}
	}
	return out
}

func TestKeepVectors(t *testing.T) {
	pkg := cve.PackageKey{Ecosystem: stacks.Npm, Name: "left-pad"}
	t.Run("cut at 16, top-level first", func(t *testing.T) {
		r := decodeRecord(t, map[string]any{
			"id":       "GHSA-1",
			"severity": sevs("CVSS_V3", 10, "top"),
			"affected": []any{map[string]any{
				"package":  map[string]string{"ecosystem": "npm", "name": "left-pad"},
				"severity": sevs("CVSS_V4", 10, "aff"),
			}},
		})
		vs := keep(r, []cve.PackageKey{pkg}).Packages[pkg].Vectors
		if len(vs) != 16 {
			t.Fatalf("len = %d, want 16", len(vs))
		}
		if vs[0].Vector != "CVSS:3.1/top0" || vs[9].Vector != "CVSS:3.1/top9" || vs[10].Vector != "CVSS:3.1/aff0" || vs[15].Vector != "CVSS:3.1/aff5" {
			t.Fatalf("order = %v", vs)
		}
		if vs[10].Type != cve.VectorV4 {
			t.Fatalf("type = %q", vs[10].Type)
		}
	})
	t.Run("other types and long vectors dropped", func(t *testing.T) {
		long256 := "CVSS:3.1/" + strings.Repeat("A", 256-9)
		r := decodeRecord(t, map[string]any{
			"id": "GHSA-1",
			"severity": []jsonSev{
				{Type: "CVSS_V2", Score: "AV:N"},
				{Type: "cvss_v3", Score: "CVSS:3.1/lower"},
				{Type: "CVSS_V3", Score: "CVSS:3.1/" + strings.Repeat("A", 300-9)},
				{Type: "CVSS_V3", Score: long256},
				{Type: "CVSS_V3", Score: ""},
				{Type: "Ubuntu", Score: "high"},
				{Type: "CVSS_V4", Score: v4Top},
			},
		})
		vs := keep(r, []cve.PackageKey{pkg}).Packages[pkg].Vectors
		want := []cve.Vector{{Type: cve.VectorV3, Vector: long256}, {Type: cve.VectorV4, Vector: v4Top}}
		if !reflect.DeepEqual(vs, want) {
			t.Fatalf("vectors = %v, want %v", vs, want)
		}
	})
	t.Run("affected of another package not used", func(t *testing.T) {
		r := decodeRecord(t, map[string]any{
			"id": "GHSA-1",
			"affected": []any{
				map[string]any{"package": map[string]string{"ecosystem": "npm", "name": "other"}, "severity": sevs("CVSS_V3", 1, "o")},
				map[string]any{"package": map[string]string{"ecosystem": "PyPI", "name": "left-pad"}, "severity": sevs("CVSS_V3", 1, "p")},
			},
		})
		if vs := keep(r, []cve.PackageKey{pkg}).Packages[pkg].Vectors; len(vs) != 0 {
			t.Fatalf("vectors = %v, want none", vs)
		}
	})
}

func fixedEvents(vals ...string) []map[string]string {
	out := []map[string]string{{"introduced": "0"}}
	for _, v := range vals {
		out = append(out, map[string]string{"fixed": v})
	}
	return out
}

func TestKeepFixed(t *testing.T) {
	t.Run("only SEMVER and ECOSYSTEM ranges of matching packages", func(t *testing.T) {
		r := decodeRecord(t, map[string]any{
			"id": "PYSEC-1",
			"affected": []any{
				map[string]any{
					"package": map[string]string{"ecosystem": "PyPI", "name": "Zope.Interface"},
					"ranges": []any{
						map[string]any{"type": "GIT", "events": fixedEvents("deadbeef")},
						map[string]any{"type": "SEMVER", "events": fixedEvents("1.0.1")},
						map[string]any{"type": "ecosystem", "events": fixedEvents("9.9")},
						map[string]any{"type": "ECOSYSTEM", "events": fixedEvents("1.2")},
					},
				},
				map[string]any{
					"package": map[string]string{"ecosystem": "pypi", "name": "zope-interface"},
					"ranges":  []any{map[string]any{"type": "ECOSYSTEM", "events": fixedEvents("8.8")}},
				},
				map[string]any{
					"package": map[string]string{"ecosystem": "PyPI", "name": "zope_interface"},
					"ranges":  []any{map[string]any{"type": "ECOSYSTEM", "events": fixedEvents("2.0")}},
				},
			},
		})
		pkg := cve.PackageKey{Ecosystem: stacks.PyPI, Name: "zope-interface"}
		got := keep(r, []cve.PackageKey{pkg}).Packages[pkg].Fixed
		if fmt.Sprint(got) != "[1.0.1 1.2 2.0]" {
			t.Fatalf("fixed = %v, want [1.0.1 1.2 2.0]", got)
		}
	})
	t.Run("Packagist names lower-cased, Go names exact", func(t *testing.T) {
		r := decodeRecord(t, map[string]any{
			"id": "GHSA-1",
			"affected": []any{
				map[string]any{
					"package": map[string]string{"ecosystem": "Packagist", "name": "Vendor/Pkg"},
					"ranges":  []any{map[string]any{"type": "ECOSYSTEM", "events": fixedEvents("1.1")}},
				},
				map[string]any{
					"package": map[string]string{"ecosystem": "Go", "name": "example.com/Mod"},
					"ranges":  []any{map[string]any{"type": "SEMVER", "events": fixedEvents("2.2.0")}},
				},
			},
		})
		pk := cve.PackageKey{Ecosystem: stacks.Packagist, Name: "vendor/pkg"}
		goLower := cve.PackageKey{Ecosystem: stacks.Go, Name: "example.com/mod"}
		goExact := cve.PackageKey{Ecosystem: stacks.Go, Name: "example.com/Mod"}
		a := keep(r, []cve.PackageKey{pk, goLower, goExact})
		if fmt.Sprint(a.Packages[pk].Fixed) != "[1.1]" || len(a.Packages[goLower].Fixed) != 0 || fmt.Sprint(a.Packages[goExact].Fixed) != "[2.2.0]" {
			t.Fatalf("packages = %+v", a.Packages)
		}
	})
	t.Run("bytes checked and 25 cut to 20", func(t *testing.T) {
		vals := []string{"", "1.0\x01", "1 0", "1.0é", strings.Repeat("9", 129), strings.Repeat("8", 128)}
		for i := range 25 {
			vals = append(vals, fmt.Sprintf("1.%d", i))
		}
		r := decodeRecord(t, map[string]any{
			"id": "GHSA-1",
			"affected": []any{map[string]any{
				"package": map[string]string{"ecosystem": "npm", "name": "left-pad"},
				"ranges":  []any{map[string]any{"type": "SEMVER", "events": fixedEvents(vals...)}},
			}},
		})
		pkg := cve.PackageKey{Ecosystem: stacks.Npm, Name: "left-pad"}
		got := keep(r, []cve.PackageKey{pkg}).Packages[pkg].Fixed
		if len(got) != 20 || got[0] != strings.Repeat("8", 128) || got[1] != "1.0" || got[19] != "1.18" {
			t.Fatalf("fixed = %v", got)
		}
	})
}

func TestKeepAliasesAndSummary(t *testing.T) {
	aliases := []string{"bad alias", "", "../x"}
	for i := range 60 {
		aliases = append(aliases, fmt.Sprintf("CVE-2026-%05d", i))
	}
	r := decodeRecord(t, map[string]any{
		"id":      "GHSA-1",
		"aliases": aliases,
		"summary": "a\tb\u200dc\u2029d" + strings.Repeat("é", 200),
	})
	a := keep(r, nil)
	if len(a.Aliases) != 50 || a.Aliases[0] != "CVE-2026-00000" || a.Aliases[49] != "CVE-2026-00049" {
		t.Fatalf("aliases = %v", a.Aliases)
	}
	if want := cve.CleanSummary(r.Summary, cve.MaxSummaryBytes); a.Summary != want || !strings.HasPrefix(a.Summary, "abcd") || !strings.HasSuffix(a.Summary, "…") {
		t.Fatalf("summary = %q", a.Summary)
	}
	if a.Packages == nil || len(a.Packages) != 0 {
		t.Fatalf("packages = %v, want empty", a.Packages)
	}
}

func TestWithdrawnField(t *testing.T) {
	for raw, want := range map[string]bool{
		`{"id":"x"}`:                    false,
		`{"id":"x","withdrawn":null}`:   false,
		`{"id":"x","withdrawn":""}`:     false,
		`{"id":"x","withdrawn":"2026"}`: true,
		`{"id":"x","withdrawn":true}`:   true,
	} {
		var r record
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if r.withdrawn() != want {
			t.Fatalf("%s: withdrawn = %v, want %v", raw, r.withdrawn(), want)
		}
	}
}
