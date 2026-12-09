// Package manifest reads the stack files a project uploads (ADR 0016
// decisions 4 to 8): composer.lock, composer.json, package-lock.json and
// package.json, read as JSON; pnpm-lock.yaml, yarn.lock, go.mod and
// requirements.txt, read by line scanners. It implements stacks.Parser.
//
// The files are hostile input read in-process, so every parser reads in
// one streaming pass and holds the bounds of ADR 0016 decision 8 as
// entries arrive: the input must be UTF-8 (a leading BOM is dropped); JSON
// is walked token by token with its depth counted on every token, skipped
// members included, and nothing but a scalar is ever decoded; a line
// longer than 64 KiB, physical or joined, refuses the file; packages are
// gathered in a stacks.Collector, which checks each entry and refuses the
// 20,001st distinct one. A panic in a parser refuses the file with
// stacks.ReasonInternal.
//
// It imports only the standard library and internal/stacks (a test
// asserts it).
package manifest
