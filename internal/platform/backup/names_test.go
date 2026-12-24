package backup

import (
	"testing"
	"time"
)

// TestNames checks ADR 0025 decision 3: a backup name is the UTC time in
// the 20060102T150405Z layout, and a name parses only when formatting its
// time again gives the same name.
func TestNames(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	if got := formatName(at); got != "20261219T200000Z" {
		t.Errorf("formatName(%v) = %q, want %q", at, got, "20261219T200000Z")
	}
	back, ok := parseName("20261219T200000Z")
	if !ok || !back.Equal(at) {
		t.Errorf("parseName(%q) = %v, %v; want %v, true", "20261219T200000Z", back, ok, at)
	}
	local := time.Date(2026, 12, 20, 3, 0, 0, 0, time.FixedZone("plus7", 7*3600))
	if got := formatName(local); got != "20261219T200000Z" {
		t.Errorf("formatName(%v) = %q, want its UTC instant %q", local, got, "20261219T200000Z")
	}

	for _, s := range []string{
		"20261219T200000Z.tmp",
		"20261219T200000.5Z",
		"20261219T200000z",
		"20261219T240000Z",
		"20260230T000000Z",
		"2026-12-19T20:00:00Z",
		"",
	} {
		if got, ok := parseName(s); ok {
			t.Errorf("parseName(%q) = %v, true; want refused", s, got)
		}
	}
}

// TestIsName checks that IsName accepts a backup name with or without
// TmpSuffix and nothing else.
func TestIsName(t *testing.T) {
	t.Parallel()

	for s, want := range map[string]bool{
		"20261219T200000Z":         true,
		"20261219T200000Z.tmp":     true,
		"20261219T200000Z.tmp.tmp": false,
		"20261219T200000Z.tmpx":    false,
		"lost+found":               false,
		".tmp":                     false,
		"":                         false,
	} {
		if got := IsName(s); got != want {
			t.Errorf("IsName(%q) = %v, want %v", s, got, want)
		}
	}
}

// TestParseSnapshotName checks the pre-migration snapshot name of ADR 0005
// decision 3 as this plan reads it: unpadded, non-negative decimals and a
// time that round-trips through the name layout.
func TestParseSnapshotName(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, s := range []string{
		"pre-migration-v0-to-v3-20261201T000000Z.db",
		"pre-migration-v12-to-v13-20261201T000000Z.db",
	} {
		got, ok := parseSnapshotName(s)
		if !ok || !got.Equal(want) {
			t.Errorf("parseSnapshotName(%q) = %v, %v; want %v, true", s, got, ok, want)
		}
	}

	for _, s := range []string{
		"pre-migration-v01-to-v3-20261201T000000Z.db",
		"pre-migration-v0-to-v03-20261201T000000Z.db",
		"pre-migration-v-1-to-v3-20261201T000000Z.db",
		"pre-migration-v0-to-v-1-20261201T000000Z.db",
		"pre-migration-v+1-to-v3-20261201T000000Z.db",
		"pre-migration-v1a-to-v3-20261201T000000Z.db",
		"pre-migration-v1-to-v3a-20261201T000000Z.db",
		"pre-migration-v-to-v3-20261201T000000Z.db",
		"pre-migration-v0-to-v3-20261201T000000Z.db.tmp",
		"pre-migration-v0-to-v3-20261201T000000Z.db.tmp-journal",
		"pre-migration-v0-v3-20261201T000000Z.db",
		"pre-migration-v0-to-v3-20261201T240000Z.db",
		"pre-migration-v0-to-v3-2026-12-01T00:00:00Z.db",
		"pre-migration-v0-to-v3.db",
		"pre-migration-v0-to-v3-20261201T000000Z",
		"20261201T000000Z.db",
		"",
	} {
		if got, ok := parseSnapshotName(s); ok {
			t.Errorf("parseSnapshotName(%q) = %v, true; want refused", s, got)
		}
	}
}
