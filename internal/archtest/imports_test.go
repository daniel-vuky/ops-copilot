package archtest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// allowedThirdParty lists third-party import paths a domain package may use.
// Adding one needs an ADR (ADR 0001 §1).
var allowedThirdParty = map[string]bool{
	// The NFKC step of the search fold (ADR 0010 §3).
	"golang.org/x/text/unicode/norm": true,
}

// mcpSDK is the module path of the MCP SDK, which only adapters and cmd
// tests may import (ADR 0014 decision 1).
const mcpSDK = "github.com/modelcontextprotocol/go-sdk"

// Reasons reported in a violation.
const (
	reasonAdapter      = "domain package imports an adapter package"
	reasonThirdParty   = "domain package imports a third-party package"
	reasonWebNotStdlib = "web package imports a non-standard-library package"
	reasonMCPSDK       = "the MCP SDK is imported outside an adapter or a cmd test"
	reasonNotifyNet    = "notify domain package imports net/smtp, net/http or crypto/tls"
	reasonCVSS         = "go-cvss is imported outside internal/cve/adapters/cvss"
	reasonCVENet       = "cve domain package imports net/http or encoding/xml"
	reasonInvestigator = "docstools imports the investigator"
	reasonNewRelic     = "docstools imports the New Relic tools"
	reasonNewRelicNet  = "nrtools domain package imports net/http"
	reasonCompany      = "docstools imports the company MCP proxy"
	reasonCompanyNet   = "companymcp domain package imports net/http"
	reasonOverview     = "a package under internal imports the dashboard's overview"
	reasonOverviewConf = "overview imports the server configuration"
	reasonAnthropicSDK = "the Anthropic SDK is imported outside internal/investigations/adapters/anthropicapi"
	reasonTestKit      = "investigatortest is imported by a non-test file outside its own directory"
	reasonTestKitTest  = "investigatortest is imported by a test file outside an external test package"
)

// violation is one import that breaks the rule.
type violation struct {
	File   string // slash-separated path of the importing file
	Import string // the imported package path
	Reason string // why the import is not allowed
}

// notifyDomain is the directory of the notify domain, whose non-adapter
// packages must not import notifyNetImports (ADR 0017 decision 1).
const notifyDomain = "internal/notify"

// notifyNetImports are the packages, with their sub-packages, that notify
// domain code must not import: the transports belong to its adapters.
var notifyNetImports = []string{"net/smtp", "net/http", "crypto/tls"}

// cvssModule is the module path of go-cvss, which only cvssAdapter, with
// its sub-packages, may import (ADR 0020 decision 1).
const (
	cvssModule  = "github.com/pandatix/go-cvss"
	cvssAdapter = "internal/cve/adapters/cvss"
)

// anthropicModule is the module path of the Anthropic SDK, of any major
// version, which only anthropicAdapter, with its sub-packages, may import (ADR
// 0033 decision 1).
const (
	anthropicModule  = "github.com/anthropics/anthropic-sdk-go"
	anthropicAdapter = "internal/investigations/adapters/anthropicapi"
)

// cveDomain is the directory of the CVE domain, whose non-adapter packages
// must not import cveNetImports (ADR 0020 decision 1, ADR 0018 decision
// 2).
const cveDomain = "internal/cve"

// cveNetImports are the packages, with their sub-packages, that CVE domain
// code must not import: HTTP and XML belong to its adapters.
var cveNetImports = []string{"net/http", "encoding/xml"}

// docstoolsTree is the directory of the document tools with the adapter of
// public /mcp. Nothing in it, adapters included, may import
// investigatorTree (a path inside the module) or a package below it, so no
// tool of the investigator can reach public /mcp (ADR 0021 decision 1).
const (
	docstoolsTree    = "internal/docstools"
	investigatorTree = "internal/investigator"
)

// nrtoolsTree is the directory of the New Relic questions with the adapter
// that calls New Relic. Nothing under docstoolsTree, adapters included, may
// import it (a path inside the module) or a package below it, and its
// non-adapter packages must not import nrtoolsNetImport or a sub-package (ADR
// 0022 decision 1).
const (
	nrtoolsTree      = "internal/nrtools"
	nrtoolsNetImport = "net/http"
)

// companyTree is the directory of the proxy to the company MCP with the
// adapter that calls it. Nothing under docstoolsTree, adapters included, may
// import it (a path inside the module) or a package below it, and its
// non-adapter packages must not import companyNetImport or a sub-package (ADR
// 0023 decision 1).
const (
	companyTree      = "internal/companymcp"
	companyNetImport = "net/http"
)

// overviewTree is the directory of the dashboard's overview with its HTTP
// adapter. Nothing in it, adapters included, may import configPkg (a path
// inside the module) or a package below it, and nothing else under internal,
// adapters included, may import overviewTree or a package below it: only cmd
// wires it (ADR 0031 decision 1, ADR 0019 decision 1).
const (
	overviewTree = "internal/overview"
	configPkg    = "internal/platform/config"
)

// investigatortestDir is the directory of the fake adapter and the shared
// adapter test set. Only test files of an external test package (a package
// name ending in "_test") may import it (a path inside the module) or a
// package below it; a non-test file may only in investigatortestDir itself
// (ADR 0024 decision 1). It is the one rule that test files are held to.
const investigatortestDir = "internal/investigations/investigatortest"

// walkRoots are the trees checkImports walks. Each must exist.
var walkRoots = []string{"internal", "cmd", "web"}

// skipPaths are directories below a walk root that are never walked: this
// package, and the frontend dependencies and build output under web, which
// hold no Go code of this module.
var skipPaths = map[string]bool{
	"internal/archtest": true,
	"web/node_modules":  true,
	"web/dist":          true,
}

// checkImports walks the internal, cmd and web trees of fsys and returns
// every import that breaks the rules, in walk (lexical) order. module is
// the module path from go.mod. Test files are held only to the
// investigatortest rule (testKitViolation), which every file of every tree
// is held to first. Under internal and cmd, no file outside cvssAdapter may
// import go-cvss (ADR 0020 decision 1), no file outside anthropicAdapter may
// import the Anthropic SDK (ADR 0033 decision 1) and no file under
// docstoolsTree may import the investigator (ADR 0021 decision 1), the New
// Relic tools (ADR 0022 decision 1) or the company MCP proxy (ADR 0023
// decision 1). No file under overviewTree may
// import configPkg, and no other file under internal may import overviewTree
// (ADR 0031 decision 1). Apart from that, files in an
// adapters directory may import anything, and every other file there may not
// import the MCP SDK (ADR 0014 decision 1). Domain packages under internal are
// held to importViolation too; cmd, which wires adapters, is not. Domain
// packages under internal/notify are also held to notifyImportViolation, those
// under internal/cve to cveImportViolation, those under internal/nrtools to
// nrtoolsImportViolation and those under internal/companymcp to
// companyImportViolation. Files under web are held to webImportViolation.
func checkImports(fsys fs.FS, module string) ([]violation, error) {
	var out []violation
	fset := token.NewFileSet()

	for _, root := range walkRoots {
		err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if (p != root && skipDir(d.Name())) || skipPaths[p] {
					return fs.SkipDir
				}
				return nil
			}
			if skipFile(d.Name()) {
				return nil
			}

			src, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, p, src, parser.ImportsOnly)
			if err != nil {
				return fmt.Errorf("parse %s: %w", p, err)
			}
			test := strings.HasSuffix(d.Name(), "_test.go")
			web := root == "web"
			dir := path.Dir(p)
			adapter := !web && hasSegment(dir, "adapters")

			for _, spec := range f.Imports {
				imp, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return fmt.Errorf("%s: import %s: %w", p, spec.Path.Value, err)
				}
				var reason string
				switch {
				case inTree(imp, module+"/"+investigatortestDir):
					reason = testKitViolation(dir, f.Name.Name, test)
				case test:
					// No other rule holds test files.
				case web:
					reason = webImportViolation(imp, module)
				case inTree(imp, cvssModule) && !inTree(dir, cvssAdapter):
					reason = reasonCVSS
				case inTree(imp, anthropicModule) && !inTree(dir, anthropicAdapter):
					reason = reasonAnthropicSDK
				case inTree(dir, docstoolsTree) && inTree(imp, module+"/"+investigatorTree):
					reason = reasonInvestigator
				case inTree(dir, docstoolsTree) && inTree(imp, module+"/"+nrtoolsTree):
					reason = reasonNewRelic
				case inTree(dir, docstoolsTree) && inTree(imp, module+"/"+companyTree):
					reason = reasonCompany
				case inTree(dir, overviewTree) && inTree(imp, module+"/"+configPkg):
					reason = reasonOverviewConf
				case root == "internal" && !inTree(dir, overviewTree) && inTree(imp, module+"/"+overviewTree):
					reason = reasonOverview
				case adapter:
					// Adapters may import anything else.
				case inTree(imp, mcpSDK):
					reason = reasonMCPSDK
				case root != "cmd":
					reason = importViolation(imp, module)
					if reason == "" && inTree(dir, notifyDomain) {
						reason = notifyImportViolation(imp)
					}
					if reason == "" && inTree(dir, cveDomain) {
						reason = cveImportViolation(imp)
					}
					if reason == "" && inTree(dir, nrtoolsTree) {
						reason = nrtoolsImportViolation(imp)
					}
					if reason == "" && inTree(dir, companyTree) {
						reason = companyImportViolation(imp)
					}
				}
				if reason != "" {
					out = append(out, violation{File: p, Import: imp, Reason: reason})
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return out, nil
}

// skipDir reports whether a directory below a walk root is left out. Like
// the go tool, it ignores testdata and names starting with "." or "_".
func skipDir(name string) bool {
	return name == "testdata" || hasIgnoredPrefix(name)
}

// skipFile reports whether a file is left out: anything that is not a Go
// file, and, like the go tool, names starting with "." or "_".
func skipFile(name string) bool {
	return !strings.HasSuffix(name, ".go") || hasIgnoredPrefix(name)
}

// testKitViolation returns why a file in dir, of package pkg, may not import
// investigatortest or a package below it, or "" when it may (ADR 0024
// decision 1). test says whether it is a test file.
func testKitViolation(dir, pkg string, test bool) string {
	switch {
	case test && !strings.HasSuffix(pkg, "_test"):
		return reasonTestKitTest
	case !test && dir != investigatortestDir:
		return reasonTestKit
	default:
		return ""
	}
}

// hasIgnoredPrefix reports whether the go tool ignores a file or directory
// with this name.
func hasIgnoredPrefix(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// importViolation returns why a domain package may not import imp, or ""
// when the import is allowed.
func importViolation(imp, module string) string {
	if hasSegment(imp, "adapters") {
		return reasonAdapter
	}
	first, _, _ := strings.Cut(imp, "/")
	inModule := imp == module || strings.HasPrefix(imp, module+"/")
	if strings.Contains(first, ".") && !inModule && !allowedThirdParty[imp] {
		return reasonThirdParty
	}
	return ""
}

// notifyImportViolation returns why a notify domain package may not import
// imp, or "" when the import is allowed.
func notifyImportViolation(imp string) string {
	for _, banned := range notifyNetImports {
		if inTree(imp, banned) {
			return reasonNotifyNet
		}
	}
	return ""
}

// cveImportViolation returns why a CVE domain package may not import imp,
// or "" when the import is allowed.
func cveImportViolation(imp string) string {
	for _, banned := range cveNetImports {
		if inTree(imp, banned) {
			return reasonCVENet
		}
	}
	return ""
}

// nrtoolsImportViolation returns why an nrtools domain package may not import
// imp, or "" when the import is allowed.
func nrtoolsImportViolation(imp string) string {
	if inTree(imp, nrtoolsNetImport) {
		return reasonNewRelicNet
	}
	return ""
}

// companyImportViolation returns why a companymcp domain package may not
// import imp, or "" when the import is allowed.
func companyImportViolation(imp string) string {
	if inTree(imp, companyNetImport) {
		return reasonCompanyNet
	}
	return ""
}

// inTree reports whether the slash-separated path p is root or lies below it.
func inTree(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// webImportViolation returns why a package under web may not import imp, or
// "" when the import is allowed. web may use the standard library only: no
// package of this module and no path whose first segment contains a dot.
func webImportViolation(imp, module string) string {
	first, _, _ := strings.Cut(imp, "/")
	if imp == module || strings.HasPrefix(imp, module+"/") || strings.Contains(first, ".") {
		return reasonWebNotStdlib
	}
	return ""
}

// hasSegment reports whether one of the slash-separated segments of p is seg.
func hasSegment(p, seg string) bool {
	for _, s := range strings.Split(p, "/") {
		if s == seg {
			return true
		}
	}
	return false
}

// TestRepositoryFollowsImportRule checks the real repository: no domain
// package imports an adapter or a third-party package, no notify domain
// package imports net/smtp, net/http or crypto/tls, no CVE domain package
// imports net/http or encoding/xml, no nrtools or companymcp domain package
// imports net/http, no file outside an adapter or a cmd test imports the MCP
// SDK, no file outside the CVSS adapter imports go-cvss, no file outside
// the api investigator's adapter imports the Anthropic SDK, no file under
// internal/docstools imports the investigator, the New Relic tools or the
// company MCP proxy, no file under internal/overview imports the server
// configuration, no other file under internal imports internal/overview, and
// investigatortest is imported only by test files of an external test
// package.
func TestRepositoryFollowsImportRule(t *testing.T) {
	t.Parallel()

	root := moduleRoot(t)
	fsys := os.DirFS(root)

	gomod, err := fs.ReadFile(fsys, "go.mod")
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	module := modulePath(t, gomod)

	violations, err := checkImports(fsys, module)
	if err != nil {
		t.Fatalf("checkImports: %v", err)
	}
	for _, v := range violations {
		t.Errorf("%s imports %s: %s", v.File, v.Import, v.Reason)
	}
}

// TestImportRuleCatchesViolations checks the rule against a synthetic tree.
func TestImportRuleCatchesViolations(t *testing.T) {
	t.Parallel()

	const module = "example.test/m"
	fsys := fstest.MapFS{
		"internal/billing/domain.go": goFile("billing",
			module+"/internal/billing/adapters/sql",
			module+"/internal/billing/adapters",
			"github.com/vendor/sdk",
		),
		"internal/billing/domain_test.go": goFile("billing",
			module+"/internal/billing/adapters/sql",
		),
		"internal/billing/adapters/sql/sql.go": goFile("sql",
			"github.com/vendor/sdk",
		),
		"cmd/app/main.go": goFile("main",
			module+"/internal/billing/adapters/sql",
		),
		// The MCP SDK only in adapters and cmd tests (ADR 0014 decision 1).
		"cmd/app/mcp.go":                    goFile("main", "github.com/modelcontextprotocol/go-sdk/mcp"),
		"cmd/app/mcp_test.go":               goFile("main", "github.com/modelcontextprotocol/go-sdk/mcp"),
		"cmd/app/lookalike.go":              goFile("main", "github.com/modelcontextprotocol/go-sdk-extra"),
		"internal/docs/tools.go":            goFile("docs", "github.com/modelcontextprotocol/go-sdk"),
		"internal/docs/adapters/sdk/sdk.go": goFile("sdk", "github.com/modelcontextprotocol/go-sdk/mcp"),
		// Notify domain code never imports net/smtp, net/http (or a
		// sub-package) or crypto/tls (ADR 0017 decision 1); its adapters,
		// other domains, a look-alike directory and tests may.
		"internal/notify/send.go": goFile("notify",
			"fmt",
			"net/smtp",
			"net/http",
			"crypto/tls",
			"net/mail",
			"net/netip",
			"crypto/sha256",
		),
		"internal/notify/sub/y.go":                    goFile("sub", "crypto/tls"),
		"internal/notify/x.go":                        goFile("notify", "net/http/httputil"),
		"internal/notify/x_test.go":                   goFile("notify", "net/http", "net/smtp", "crypto/tls"),
		"internal/notify/adapters/smtp/smtp.go":       goFile("smtp", "net/smtp", "crypto/tls"),
		"internal/notify/adapters/googlechat/chat.go": goFile("googlechat", "net/http", "net/http/httptrace"),
		"internal/notifyx/z.go":                       goFile("notifyx", "net/http", "crypto/tls"),
		// go-cvss only under internal/cve/adapters/cvss (ADR 0020 decision
		// 1): not in another cve adapter, a domain package, cmd or web; a
		// look-alike module and test files are not the rule's concern.
		"internal/cve/adapters/cvss/score.go": goFile("cvss", "github.com/pandatix/go-cvss/31", "github.com/pandatix/go-cvss/40"),
		"internal/cve/adapters/cvss/sub/x.go": goFile("sub", "github.com/pandatix/go-cvss/20"),
		"internal/cve/adapters/osv/client.go": goFile("osv", "net/http", "github.com/pandatix/go-cvss/31"),
		"internal/cve/adapters/cvssx/x.go":    goFile("cvssx", "github.com/pandatix/go-cvss"),
		"internal/stacks/score.go":            goFile("stacks", "github.com/pandatix/go-cvss/31"),
		"internal/stacks/cvsslike.go":         goFile("stacks", "github.com/pandatix/go-cvss-extra"),
		"cmd/app/cvss.go":                     goFile("main", "github.com/pandatix/go-cvss/31"),
		"cmd/app/cvss_test.go":                goFile("main", "github.com/pandatix/go-cvss/31"),
		"internal/cve/score_test.go":          goFile("cve", "github.com/pandatix/go-cvss/31", "net/http"),
		"web/cvss.go":                         goFile("web", "github.com/pandatix/go-cvss/31"),
		// The Anthropic SDK only under
		// internal/investigations/adapters/anthropicapi (ADR 0033 decision
		// 1): not in another adapter, a look-alike directory, a domain
		// package or cmd; a look-alike module and test files are not the
		// rule's concern.
		"internal/investigations/adapters/anthropicapi/client.go": goFile("anthropicapi",
			"github.com/anthropics/anthropic-sdk-go/v2",
			"github.com/anthropics/anthropic-sdk-go/v2/option",
		),
		"internal/investigations/adapters/anthropicapi/sub/x.go": goFile("sub", "github.com/anthropics/anthropic-sdk-go/v2"),
		"internal/investigations/adapters/anthropicapix/x.go":    goFile("anthropicapix", "github.com/anthropics/anthropic-sdk-go/v2"),
		"internal/investigations/adapters/claudecli/sdk.go":      goFile("claudecli", "github.com/anthropics/anthropic-sdk-go/v2/option"),
		// Any major version of the module, and its path without one.
		"internal/investigations/adapters/claudecli/sdkv1.go": goFile("claudecli", "github.com/anthropics/anthropic-sdk-go"),
		"internal/investigations/adapters/claudecli/sdkv3.go": goFile("claudecli", "github.com/anthropics/anthropic-sdk-go/v3/option"),
		"internal/investigations/sdk.go":                      goFile("investigations", "github.com/anthropics/anthropic-sdk-go/v2"),
		"internal/investigations/sdk_test.go":                 goFile("investigations", "github.com/anthropics/anthropic-sdk-go/v2"),
		"internal/investigations/sdklike.go":                  goFile("investigations", "github.com/anthropics/anthropic-sdk-go-extra"),
		"cmd/app/anthropic.go":                                goFile("main", "github.com/anthropics/anthropic-sdk-go/v2"),
		// Non-adapter internal/cve code never imports net/http (or a
		// sub-package) or encoding/xml (ADR 0020 decision 1, ADR 0018
		// decision 2); its adapters, other domains and a look-alike
		// directory may.
		"internal/cve/scan.go":                    goFile("cve", "net/http", "encoding/xml", "encoding/json", "net/url"),
		"internal/cve/sub/y.go":                   goFile("sub", "net/http/httptest"),
		"internal/cve/adapters/zerowire/feed.go":  goFile("zerowire", "net/http", "encoding/xml"),
		"internal/cve/adapters/httpapi/routes.go": goFile("httpapi", "net/http"),
		"internal/cvex/z.go":                      goFile("cvex", "net/http", "encoding/xml"),
		"internal/billing/xml.go":                 goFile("billing", "encoding/xml"),
		"internal/billing/http.go":                goFile("billing", "net/http", "net/smtp"),
		// Nothing under internal/docstools imports the investigator (ADR
		// 0021 decision 1), its adapters included; the investigator may
		// import docstools, cmd wires both, and look-alike directories and
		// test files are not the rule's concern.
		"internal/docstools/tools.go": goFile("docstools", module+"/internal/investigator", module+"/internal/investigatorx"),
		"internal/docstools/adapters/mcpsdk/server.go": goFile("mcpsdk",
			"github.com/modelcontextprotocol/go-sdk/mcp",
			module+"/internal/docstools",
			module+"/internal/investigator",
			module+"/internal/investigator/adapters/mcpsdk",
		),
		"internal/docstools/adapters/mcpsdk/server_test.go": goFile("mcpsdk", module+"/internal/investigator"),
		"internal/docstoolsx/x.go":                          goFile("docstoolsx", module+"/internal/investigator"),
		"internal/investigator/doctools.go":                 goFile("investigator", module+"/internal/docstools"),
		"internal/investigator/adapters/mcpsdk/server.go":   goFile("mcpsdk", module+"/internal/investigator"),
		"cmd/app/investigator.go":                           goFile("main", module+"/internal/investigator", module+"/internal/docstools"),
		// Nothing under internal/docstools imports internal/nrtools either,
		// its adapters included, and no file of internal/nrtools outside its
		// adapters imports net/http or a sub-package (ADR 0022 decision 1).
		// The investigator and cmd may import it; a look-alike directory and
		// test files are not the rule's concern.
		"internal/docstools/newrelic.go": goFile("docstools", module+"/internal/nrtools", module+"/internal/nrtoolsx"),
		"internal/docstools/adapters/mcpsdk/newrelic.go": goFile("mcpsdk",
			module+"/internal/nrtools",
			module+"/internal/nrtools/adapters/nerdgraph",
		),
		"internal/docstools/newrelic_test.go":         goFile("docstools", module+"/internal/nrtools"),
		"internal/investigator/newrelictools.go":      goFile("investigator", module+"/internal/nrtools"),
		"internal/nrtools/tools.go":                   goFile("nrtools", "net/http", "net/url", module+"/internal/secretfilter"),
		"internal/nrtools/sub/y.go":                   goFile("sub", "net/http/httptrace"),
		"internal/nrtools/tools_test.go":              goFile("nrtools", "net/http"),
		"internal/nrtools/adapters/nerdgraph/call.go": goFile("nerdgraph", "net/http", module+"/internal/nrtools"),
		"internal/nrtoolsx/z.go":                      goFile("nrtoolsx", "net/http"),
		"cmd/app/newrelic.go":                         goFile("main", module+"/internal/nrtools", module+"/internal/nrtools/adapters/nerdgraph"),
		// Nothing under internal/docstools imports internal/companymcp
		// either, its adapters included, and no file of internal/companymcp
		// outside its adapters imports net/http or a sub-package (ADR 0023
		// decision 1) or the MCP SDK (ADR 0014 decision 1). The investigator
		// and cmd may import it; a look-alike directory and test files are
		// not the rule's concern.
		"internal/docstools/company.go": goFile("docstools", module+"/internal/companymcp", module+"/internal/companymcpx"),
		"internal/docstools/adapters/mcpsdk/company.go": goFile("mcpsdk",
			module+"/internal/companymcp",
			module+"/internal/companymcp/adapters/mcpclient",
		),
		"internal/docstools/company_test.go":    goFile("docstools", module+"/internal/companymcp"),
		"internal/investigator/companytools.go": goFile("investigator", module+"/internal/companymcp"),
		"internal/companymcp/proxy.go":          goFile("companymcp", "net/http", "net/url", module+"/internal/projects"),
		"internal/companymcp/sdk.go":            goFile("companymcp", "github.com/modelcontextprotocol/go-sdk/mcp"),
		"internal/companymcp/sub/y.go":          goFile("sub", "net/http/httptrace"),
		"internal/companymcp/proxy_test.go":     goFile("companymcp", "net/http"),
		"internal/companymcp/adapters/mcpclient/client.go": goFile("mcpclient",
			"net/http",
			"github.com/modelcontextprotocol/go-sdk/mcp",
			module+"/internal/companymcp",
		),
		"internal/companymcpx/z.go": goFile("companymcpx", "net/http"),
		"cmd/app/company.go":        goFile("main", module+"/internal/companymcp", module+"/internal/companymcp/adapters/mcpclient"),
		// Nothing under internal/overview imports internal/platform/config,
		// its adapters included, and nothing else under internal imports
		// internal/overview, adapters included (ADR 0031 decision 1). It may
		// import other domains, cmd wires it, and look-alike directories and
		// test files are not the rule's concern.
		"internal/overview/service.go": goFile("overview",
			module+"/internal/platform/config",
			module+"/internal/platform/configx",
			module+"/internal/investigations",
		),
		"internal/overview/service_test.go": goFile("overview", module+"/internal/platform/config"),
		"internal/overview/adapters/httpapi/routes.go": goFile("httpapi",
			module+"/internal/overview",
			module+"/internal/platform/config",
		),
		"internal/overviewx/x.go":              goFile("overviewx", module+"/internal/platform/config"),
		"internal/reports/view.go":             goFile("reports", module+"/internal/overview", module+"/internal/overviewx"),
		"internal/reports/view_test.go":        goFile("reports", module+"/internal/overview"),
		"internal/reports/adapters/api/api.go": goFile("api", module+"/internal/overview", module+"/internal/overview/adapters/httpapi"),
		"internal/docstools/overview.go":       goFile("docstools", module+"/internal/overview"),
		"cmd/app/overview.go":                  goFile("main", module+"/internal/overview", module+"/internal/overview/adapters/httpapi", module+"/internal/platform/config"),
		// investigatortest is imported only by test files of an external
		// test package (ADR 0024 decision 1): not by a non-test file outside
		// its own directory, adapters and cmd included, and not by a test
		// file of an internal test package; a look-alike path is not the
		// rule's concern.
		"internal/investigations/investigatortest/fake.go": goFile("investigatortest", module+"/internal/investigations"),
		"internal/investigations/investigatortest/fake_test.go": goFile("investigatortest_test",
			module+"/internal/investigations/investigatortest",
		),
		"internal/investigations/investigatortest/sub/y.go": goFile("sub", module+"/internal/investigations/investigatortest"),
		"internal/investigations/attempt_test.go": goFile("investigations_test",
			module+"/internal/investigations/investigatortest",
		),
		"internal/investigations/inner_test.go": goFile("investigations",
			module+"/internal/investigations/investigatortest",
		),
		"internal/investigations/wiring.go": goFile("investigations",
			module+"/internal/investigations/investigatortest",
			module+"/internal/investigations/investigatortestx",
		),
		"internal/investigations/adapters/claudecli/cli.go": goFile("claudecli",
			module+"/internal/investigations/investigatortest",
		),
		"internal/investigations/adapters/claudecli/cli_test.go": goFile("claudecli_test",
			module+"/internal/investigations/investigatortest",
		),
		"cmd/app/runs.go":      goFile("main", module+"/internal/investigations/investigatortest"),
		"cmd/app/runs_test.go": goFile("main", module+"/internal/investigations/investigatortest"),
		"internal/billing/ok.go": goFile("billing",
			"fmt",
			module+"/internal/platform/clock",
		),
		// Allowed by ADR 0010 §3; the rest of golang.org/x/text is not.
		"internal/billing/fold.go":  goFile("billing", "golang.org/x/text/unicode/norm"),
		"internal/billing/title.go": goFile("billing", "golang.org/x/text/cases"),
		// Ignored like the go tool does: none of these may report.
		"internal/billing/_gen.go":          goFile("billing", "github.com/vendor/sdk"),
		"internal/billing/.hidden.go":       goFile("billing", "github.com/vendor/sdk"),
		"internal/_scratch/x.go":            goFile("x", "github.com/vendor/sdk"),
		"internal/.cache/x.go":              goFile("x", "github.com/vendor/sdk"),
		"internal/billing/testdata/x.go":    goFile("x", "github.com/vendor/sdk"),
		"internal/billing/notes.txt":        &fstest.MapFile{Data: []byte("not go")},
		"internal/archtest/fixture_rule.go": goFile("archtest", "github.com/vendor/sdk"),
		// web is walked with the stdlib-only rule and no adapters exemption;
		// its node_modules and dist are not walked.
		"web/embed.go": goFile("web",
			"embed",
			module+"/internal/platform/clock",
			"github.com/vendor/sdk",
		),
		"web/adapters/x/x.go":     goFile("x", "github.com/vendor/sdk"),
		"web/embed_test.go":       goFile("web", "github.com/vendor/sdk"),
		"web/node_modules/x.go":   goFile("x", "github.com/vendor/sdk"),
		"web/node_modules/p/y.go": goFile("y", "github.com/vendor/sdk"),
		"web/dist/x.go":           goFile("x", "github.com/vendor/sdk"),
		"web/dist/app/y.go":       goFile("y", "github.com/vendor/sdk"),
	}

	got, err := checkImports(fsys, module)
	if err != nil {
		t.Fatalf("checkImports: %v", err)
	}

	want := []struct {
		name, file, imp, reason string
	}{
		{"adapter subpackage", "internal/billing/domain.go", module + "/internal/billing/adapters/sql", reasonAdapter},
		{"adapters segment at end", "internal/billing/domain.go", module + "/internal/billing/adapters", reasonAdapter},
		{"vendor sdk", "internal/billing/domain.go", "github.com/vendor/sdk", reasonThirdParty},
		{"x/text outside norm", "internal/billing/title.go", "golang.org/x/text/cases", reasonThirdParty},
		{"net/http in companymcp", "internal/companymcp/proxy.go", "net/http", reasonCompanyNet},
		{"MCP SDK in companymcp", "internal/companymcp/sdk.go", "github.com/modelcontextprotocol/go-sdk/mcp", reasonMCPSDK},
		{"net/http sub-package in a companymcp sub-package", "internal/companymcp/sub/y.go", "net/http/httptrace", reasonCompanyNet},
		{"go-cvss module root in a look-alike adapter", "internal/cve/adapters/cvssx/x.go", "github.com/pandatix/go-cvss", reasonCVSS},
		{"go-cvss in another cve adapter", "internal/cve/adapters/osv/client.go", "github.com/pandatix/go-cvss/31", reasonCVSS},
		{"net/http in cve", "internal/cve/scan.go", "net/http", reasonCVENet},
		{"encoding/xml in cve", "internal/cve/scan.go", "encoding/xml", reasonCVENet},
		{"net/http sub-package in a cve sub-package", "internal/cve/sub/y.go", "net/http/httptest", reasonCVENet},
		{"MCP SDK in a domain package", "internal/docs/tools.go", "github.com/modelcontextprotocol/go-sdk", reasonMCPSDK},
		{"companymcp in a docstools adapter", "internal/docstools/adapters/mcpsdk/company.go", module + "/internal/companymcp", reasonCompany},
		{"companymcp adapter in a docstools adapter", "internal/docstools/adapters/mcpsdk/company.go", module + "/internal/companymcp/adapters/mcpclient", reasonCompany},
		{"nrtools in a docstools adapter", "internal/docstools/adapters/mcpsdk/newrelic.go", module + "/internal/nrtools", reasonNewRelic},
		{"nrtools adapter in a docstools adapter", "internal/docstools/adapters/mcpsdk/newrelic.go", module + "/internal/nrtools/adapters/nerdgraph", reasonNewRelic},
		{"investigator in a docstools adapter", "internal/docstools/adapters/mcpsdk/server.go", module + "/internal/investigator", reasonInvestigator},
		{"investigator adapter in a docstools adapter", "internal/docstools/adapters/mcpsdk/server.go", module + "/internal/investigator/adapters/mcpsdk", reasonInvestigator},
		{"companymcp in docstools", "internal/docstools/company.go", module + "/internal/companymcp", reasonCompany},
		{"nrtools in docstools", "internal/docstools/newrelic.go", module + "/internal/nrtools", reasonNewRelic},
		{"overview in docstools", "internal/docstools/overview.go", module + "/internal/overview", reasonOverview},
		{"investigator in docstools", "internal/docstools/tools.go", module + "/internal/investigator", reasonInvestigator},
		{"Anthropic SDK in a look-alike adapter", "internal/investigations/adapters/anthropicapix/x.go", "github.com/anthropics/anthropic-sdk-go/v2", reasonAnthropicSDK},
		{"investigatortest in an adapter", "internal/investigations/adapters/claudecli/cli.go", module + "/internal/investigations/investigatortest", reasonTestKit},
		{"Anthropic SDK in another adapter", "internal/investigations/adapters/claudecli/sdk.go", "github.com/anthropics/anthropic-sdk-go/v2/option", reasonAnthropicSDK},
		{"Anthropic SDK without a major version", "internal/investigations/adapters/claudecli/sdkv1.go", "github.com/anthropics/anthropic-sdk-go", reasonAnthropicSDK},
		{"Anthropic SDK of another major version", "internal/investigations/adapters/claudecli/sdkv3.go", "github.com/anthropics/anthropic-sdk-go/v3/option", reasonAnthropicSDK},
		{"investigatortest in an internal test package", "internal/investigations/inner_test.go", module + "/internal/investigations/investigatortest", reasonTestKitTest},
		{"investigatortest in its own sub-package", "internal/investigations/investigatortest/sub/y.go", module + "/internal/investigations/investigatortest", reasonTestKit},
		{"Anthropic SDK in a domain package", "internal/investigations/sdk.go", "github.com/anthropics/anthropic-sdk-go/v2", reasonAnthropicSDK},
		{"look-alike of the Anthropic SDK in a domain", "internal/investigations/sdklike.go", "github.com/anthropics/anthropic-sdk-go-extra", reasonThirdParty},
		{"investigatortest in a domain package", "internal/investigations/wiring.go", module + "/internal/investigations/investigatortest", reasonTestKit},
		{"net/smtp in notify", "internal/notify/send.go", "net/smtp", reasonNotifyNet},
		{"net/http in notify", "internal/notify/send.go", "net/http", reasonNotifyNet},
		{"crypto/tls in notify", "internal/notify/send.go", "crypto/tls", reasonNotifyNet},
		{"crypto/tls in a notify sub-package", "internal/notify/sub/y.go", "crypto/tls", reasonNotifyNet},
		{"net/http sub-package in notify", "internal/notify/x.go", "net/http/httputil", reasonNotifyNet},
		{"net/http sub-package in an nrtools sub-package", "internal/nrtools/sub/y.go", "net/http/httptrace", reasonNewRelicNet},
		{"net/http in nrtools", "internal/nrtools/tools.go", "net/http", reasonNewRelicNet},
		{"configuration in an overview adapter", "internal/overview/adapters/httpapi/routes.go", module + "/internal/platform/config", reasonOverviewConf},
		{"configuration in overview", "internal/overview/service.go", module + "/internal/platform/config", reasonOverviewConf},
		{"overview in another adapter", "internal/reports/adapters/api/api.go", module + "/internal/overview", reasonOverview},
		{"overview adapter in another adapter", "internal/reports/adapters/api/api.go", module + "/internal/overview/adapters/httpapi", reasonOverview},
		{"overview in another domain", "internal/reports/view.go", module + "/internal/overview", reasonOverview},
		{"look-alike of go-cvss in a domain", "internal/stacks/cvsslike.go", "github.com/pandatix/go-cvss-extra", reasonThirdParty},
		{"go-cvss in another domain", "internal/stacks/score.go", "github.com/pandatix/go-cvss/31", reasonCVSS},
		{"Anthropic SDK in a cmd file", "cmd/app/anthropic.go", "github.com/anthropics/anthropic-sdk-go/v2", reasonAnthropicSDK},
		{"go-cvss in a cmd file", "cmd/app/cvss.go", "github.com/pandatix/go-cvss/31", reasonCVSS},
		{"MCP SDK in a cmd file", "cmd/app/mcp.go", "github.com/modelcontextprotocol/go-sdk/mcp", reasonMCPSDK},
		{"investigatortest in a cmd file", "cmd/app/runs.go", module + "/internal/investigations/investigatortest", reasonTestKit},
		{"investigatortest in a cmd test of package main", "cmd/app/runs_test.go", module + "/internal/investigations/investigatortest", reasonTestKitTest},
		{"web adapter not exempt", "web/adapters/x/x.go", "github.com/vendor/sdk", reasonWebNotStdlib},
		{"go-cvss in web", "web/cvss.go", "github.com/pandatix/go-cvss/31", reasonWebNotStdlib},
		{"web module package", "web/embed.go", module + "/internal/platform/clock", reasonWebNotStdlib},
		{"web vendor sdk", "web/embed.go", "github.com/vendor/sdk", reasonWebNotStdlib},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d violations, want %d: %+v", len(got), len(want), got)
	}
	for i, tt := range want {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			v := got[i]
			if v.File != tt.file {
				t.Errorf("File = %q, want %q", v.File, tt.file)
			}
			if v.Import != tt.imp {
				t.Errorf("Import = %q, want %q", v.Import, tt.imp)
			}
			if v.Reason != tt.reason {
				t.Errorf("Reason = %q, want %q", v.Reason, tt.reason)
			}
		})
	}
}

// TestImportRuleReportsMissingRoot checks that a missing internal, cmd or
// web directory is an error, not a silent pass.
func TestImportRuleReportsMissingRoot(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		fsys fstest.MapFS
	}{
		{"no internal", fstest.MapFS{"cmd/app/main.go": goFile("main"), "web/embed.go": goFile("web")}},
		{"no cmd", fstest.MapFS{"internal/a/a.go": goFile("a"), "web/embed.go": goFile("web")}},
		{"no web", fstest.MapFS{"internal/a/a.go": goFile("a"), "cmd/app/main.go": goFile("main")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := checkImports(tt.fsys, "example.test/m")
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("err = %v, want fs.ErrNotExist", err)
			}
		})
	}
}

// goFile returns the source of a Go file in package pkg importing imports.
func goFile(pkg string, imports ...string) *fstest.MapFile {
	var b strings.Builder
	b.WriteString("package " + pkg + "\n\nimport (\n")
	for _, imp := range imports {
		b.WriteString("\t_ \"" + imp + "\"\n")
	}
	b.WriteString(")\n")
	return &fstest.MapFile{Data: []byte(b.String())}
}

// moduleRoot walks up from the working directory to the directory holding
// go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the working directory")
		}
		dir = parent
	}
}

// modulePath returns the path on the module line of a go.mod file.
func modulePath(t *testing.T, gomod []byte) string {
	t.Helper()

	sc := bufio.NewScanner(bytes.NewReader(gomod))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan go.mod: %v", err)
	}
	t.Fatal("no module line in go.mod")
	return ""
}
