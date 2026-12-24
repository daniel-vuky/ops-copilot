package backup

import (
	"strconv"
	"strings"
	"time"
)

// The parts of a pre-migration snapshot name (ADR 0005 decision 3):
// pre-migration-v<from>-to-v<to>-<time>.db.
const (
	snapshotPrefix = "pre-migration-v"
	snapshotTo     = "-to-v"
	snapshotSuffix = ".db"
)

// formatName returns the backup name of t: its UTC time in nameLayout
// (ADR 0025 decision 3).
func formatName(t time.Time) string {
	return t.UTC().Format(nameLayout)
}

// parseName returns the time a backup name holds. ok is true only when
// formatName of that time gives s back (ADR 0025 decision 3), which
// refuses fractional seconds and any other spelling time.Parse accepts.
func parseName(s string) (time.Time, bool) {
	t, err := time.Parse(nameLayout, s)
	if err != nil || formatName(t) != s {
		return time.Time{}, false
	}
	return t, true
}

// IsName reports whether s is a backup name, or a backup name plus
// TmpSuffix (ADR 0025 decision 3). Adapters use it to tell the job's
// entries under backups/ from foreign ones.
func IsName(s string) bool {
	s, _ = strings.CutSuffix(s, TmpSuffix)
	_, ok := parseName(s)
	return ok
}

// parseSnapshotName returns the time of a pre-migration snapshot name
// pre-migration-v<from>-to-v<to>-<time>.db (ADR 0005 decision 3). ok is
// true only when <from> and <to> are unpadded non-negative decimals and
// <time> passes parseName.
func parseSnapshotName(s string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(s, snapshotPrefix)
	if !ok {
		return time.Time{}, false
	}
	if rest, ok = strings.CutSuffix(rest, snapshotSuffix); !ok {
		return time.Time{}, false
	}
	from, rest, ok := strings.Cut(rest, snapshotTo)
	if !ok || !isVersion(from) {
		return time.Time{}, false
	}
	to, at, ok := strings.Cut(rest, "-")
	if !ok || !isVersion(to) {
		return time.Time{}, false
	}
	return parseName(at)
}

// isVersion reports whether s is a schema version as a snapshot name
// spells it: a non-negative decimal that strconv gives back unchanged.
func isVersion(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0 && strconv.Itoa(n) == s
}
