// Package knowledge holds the document library of ADR 0001 §9 and ADR 0008:
// the document and page types, the type and name rules for uploads, the
// errors and fixed failure reasons, and the ports to the repository, the
// upload folder, the extraction child and the job scheduler.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1). SQLite, the file system, the
// child process, the parsers and HTTP live in internal/knowledge/adapters.
package knowledge
