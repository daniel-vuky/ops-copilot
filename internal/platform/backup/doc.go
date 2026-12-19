// Package backup is the daily backup job of ADR 0001 §4 as settled by ADR
// 0025: the platform.backup job kind, the names of backups and
// pre-migration snapshots, the order of a run, and retention.
//
// It is a domain package: it imports the standard library and
// internal/platform/clock and internal/platform/jobs only (ADR 0001 §1,
// ADR 0025 decision 1). It never builds a path and touches no file itself:
// the database copy goes through the Snapshotter port, implemented by
// internal/platform/adapters/sqlite, and every file under DATA_DIR through
// the Files port, implemented by internal/platform/backup/adapters/localfs.
package backup
