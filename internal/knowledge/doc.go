// Package knowledge holds the document library of ADR 0001 §9 and ADR 0008:
// the document and page types, the type and name rules for uploads, the
// errors and fixed failure reasons, and the ports to the repository, the
// upload folder, the extraction child and the job scheduler. It also holds
// the chunker that splits pages into search chunks (ADR 0010 §2), and the
// search fold and query phrases of ADR 0010 §3 and §4. The fold maps
// Adobe's private-use small caps and old-style figures to ASCII and every
// other private-use code point to a space (SU-24). The Embedder port is
// reserved for hybrid search and has no implementation (ADR 0001 §9).
//
// It is a domain package: it imports the standard library, the NFKC tables
// of golang.org/x/text/unicode/norm (ADR 0010 §3) and non-adapter packages
// of this module only (ADR 0001 §1). SQLite, the file system, the child
// process, the parsers and HTTP live in internal/knowledge/adapters.
package knowledge
