// Package projects holds the projects of ADR 0001 §7 as settled by ADR
// 0012 §1–§3: a name, the New Relic app names and Azure resource groups an
// alert is matched against, the repositories an investigation may read and
// the report recipients; the built-in project "Unassigned"; the rules for
// each list; and the port to the repository that keeps them.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/auth and
// internal/platform/{clock,store}. SQLite and HTTP live in
// internal/projects/adapters.
package projects
