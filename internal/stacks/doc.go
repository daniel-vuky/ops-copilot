// Package stacks holds the declared stack of a project (ADR 0001 §11 as
// settled by ADR 0016): the eight accepted file names and their
// ecosystems, name and version normalisation, the bounds and the checks of
// a file entry and a hand entry, the Collector the parsers build their
// result with, the Service, and the ports to the repository, the parsers
// and the projects domain.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely
// internal/platform/{clock,store} and internal/projects, the latter only
// for projects.UnassignedID (ADR 0016 decision 1). The parsers live in
// internal/stacks/adapters/manifest, SQLite in
// internal/stacks/adapters/sqlite and HTTP in
// internal/stacks/adapters/httpapi.
package stacks
