// Package archtest holds tests that enforce the ports and adapters import
// rule of ADR 0001 §1 on the whole repository.
//
// Domain logic lives in internal/<domain>/ and technology in
// internal/<domain>/adapters/<tech>/. A domain package (any package under
// internal/ whose directory path has no "adapters" segment) may import the
// standard library and non-adapter packages of this module only. It must not
// import an adapter package (an import path with an "adapters" segment) or a
// third-party package (a path whose first segment contains a dot and is
// outside this module), unless that package is explicitly allowed. Adapter
// packages and the commands under cmd/ are exempt. Test files are not checked.
//
// A domain package under internal/notify must not import net/smtp, net/http
// or crypto/tls, nor a sub-package of them (ADR 0017 decision 1): the
// notification domain builds messages as pure functions, and only its
// adapters under internal/notify/adapters/ talk to a mail server or to
// Google Chat.
//
// A domain package under internal/cve must not import net/http or
// encoding/xml, nor a sub-package of them (ADR 0020 decision 1, ADR 0018
// decision 2): OSV's HTTP and the Zero Wire feed's XML belong to its
// adapters. No package outside internal/cve/adapters/cvss, adapters and
// cmd included, may import github.com/pandatix/go-cvss or a package of it
// (ADR 0020 decision 1).
//
// No package outside internal/investigations/adapters/anthropicapi, adapters
// and cmd included, may import github.com/anthropics/anthropic-sdk-go, of any
// major version, or a package of it (ADR 0033 decision 1).
//
// No package under internal/docstools, its adapters included, may import
// internal/investigator or a package below it (ADR 0021 decision 1): public
// /mcp serves the document tools only, and never a tool of the
// investigator. For the same reason none may import internal/nrtools or a
// package below it (ADR 0022 decision 1), nor internal/companymcp or a package
// below it (ADR 0023 decision 1).
//
// A domain package under internal/nrtools must not import net/http, nor a
// sub-package of it (ADR 0022 decision 1): only its adapters call New Relic.
// Nor may one under internal/companymcp, for the same reason: only its adapter
// calls the company MCP (ADR 0023 decision 1).
//
// The rule walks internal/, cmd/ and web/, and each must exist. Every
// package under web/ (the go:embed of the SPA build, ADR 0001 §13) is held to
// a stricter rule: the standard library only, so no package of this module
// and no path whose first segment contains a dot, with no exemption for an
// "adapters" segment. web/node_modules and web/dist are not walked. A Go
// package added later outside these trees must be added to walkRoots in
// checkImports, or the rule will not see it.
//
// The package has no non-test code; the rule runs as part of go test ./...
package archtest
