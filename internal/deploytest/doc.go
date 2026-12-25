// Package deploytest holds tests of the files under deploy/ that a host is
// installed from (ADR 0028).
//
// The env template must list every variable config.Load reads, with its real
// default and no secret value (ADR 0028 decision 4), so a change that adds a
// variable to the binary must extend the template too. The compose file and
// the systemd units are checked as text, because no YAML or unit parser is a
// dependency of this module.
//
// The package has no non-test code; the tests run as part of go test ./...
package deploytest
