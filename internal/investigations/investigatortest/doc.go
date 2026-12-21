// Package investigatortest holds the fake adapter of the Investigator port
// and the shared adapter test set (ADR 0024 §17).
//
// A Script lists the turns of a scripted model. Fake is an adapter that
// plays one. RunConformance is the test set every adapter passes: the cli
// adapter of UC-22 plays a script with a fake claude executable that reaches
// the internal endpoint over the harness's Runs and Toolset, the api adapter
// of UC-26 with a fake Messages server.
//
// It imports package testing, so only test files may import it, and since
// it imports internal/investigations, only those of an external test
// package (a package name ending in "_test"); internal/archtest enforces it
// (ADR 0024 §1).
package investigatortest
