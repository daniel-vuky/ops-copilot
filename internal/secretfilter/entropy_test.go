package secretfilter_test

import (
	"math"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Fixed, documentation-style literals for the entropy rule. The tests
// compute their entropy rather than trusting the numbers in comments.
const (
	awsDocSample = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"                                          // ≈ 4.66, base64 with '/'
	b64URLSample = "K7gNU3sdo-OL0wNhqoVWhr3g6s1xYv72ol_pe_Unols"                                       // ≈ 4.76, base64url
	sha1Empty    = "da39a3ee5e6b4b0d3255bfef95601890afd80709"                                          // ≈ 3.74, 40 hex
	sha256Empty  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"                  // ≈ 3.67, 64 hex
	hex32        = "9f86d081884c7d659a2feaa0c55ad015"                                                  // 32 hex
	nearLimit    = "EXAMPLEexample0123456789EXAMPLEexampl"                                             // ≈ 4.32, just over 4.3
	queueName    = "order_processing_queue_v2_deadletter"                                              // ≈ 3.83
	uuidSample   = "123e4567-e89b-12d3-a456-426614174000"                                              // ≈ 3.69
	pathSample   = "invalid/api/v2/organizations/0f8fad5b/projects/settings"                           // ≈ 4.23, one base64 run
	azureID      = "/subscriptions/f47ac10b-58cc-4372-a567-0e02b2c3d479/resourceGroups/rg-orders-prod" // split at '/'
)

// entropy is the Shannon entropy of s in bits per byte.
func entropy(s string) float64 {
	counts := map[byte]int{}
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	h := 0.0
	for _, n := range counts {
		p := float64(n) / float64(len(s))
		h -= p * math.Log2(p)
	}
	return h
}

func TestEntropyFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		lit      string
		min, max float64
	}{
		{awsDocSample, 4.3, 5},
		{b64URLSample, 4.3, 5},
		{sha1Empty, 3.0, 4},
		{sha256Empty, 3.0, 4},
		{hex32, 3.0, 4},
		{nearLimit, 4.30, 4.35},
		{queueName, 0, 4.3},
		{uuidSample, 0, 4.3},
		{pathSample, 0, 4.3},
	}
	for _, tt := range tests {
		if h := entropy(tt.lit); h < tt.min || h >= tt.max {
			t.Errorf("entropy(%q) = %.3f, want in [%.1f, %.1f)", tt.lit, h, tt.min, tt.max)
		}
	}
}

func TestTextHighEntropy(t *testing.T) {
	t.Parallel()
	e := redacted("high_entropy")
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"base64 with slashes is one run", "value " + awsDocSample + " end", "value " + e + " end"},
		{"base64url", "id=" + b64URLSample, "id=" + e},
		{"padded base64", "blob " + awsDocSample + "==", "blob " + e},
		{"32 hex", "digest " + hex32, "digest " + e},
		{"just over the non-hex threshold", "blob " + nearLimit, "blob " + e},
		{"hex with trailing padding after a key", "digest=" + sha256Empty + "=", "digest=" + e},
		{"hex with padding inside a run", sha256Empty + "=x", e + "x"},
		{"64 hex", "sha256:" + sha256Empty, "sha256:" + e},
		{"40 hex without tool output", "commit " + sha1Empty, "commit " + e},
		{"an interior = splits the run", "x=" + awsDocSample, "x=" + e},
		{"a url path segment", "https://example.invalid/download/" + b64URLSample + "/file",
			"https://example.invalid/download/" + e + "/file"},
		{"after an escaped newline", `"line\n` + sha1Empty + `"`, `"line\n` + e + `"`},
		{"after a percent-escape", "q=%22" + sha1Empty + "%22", "q=%22" + e + "%22"},
		{"dots split runs", hex32 + "." + hex32, e + "." + e},
		// ADR 0013 §1: a standard-base64 run with '/' that does not score
		// is scored segment by segment.
		{"a hex token in a letter-and-digit path", "GET /reset/" + hex32 + " 200", "GET /reset/" + e + " 200"},
		{"a 64-hex key in an api path", "GET /api/v1/keys/" + sha256Empty + "?x=1", "GET /api/v1/keys/" + e + "?x=1"},
		{"two hex segments", "/a/" + hex32 + "/b/" + hex32, "/a/" + e + "/b/" + e},
		// What a second pass reads between replaced segments is scored
		// whole now, as that pass scores it.
		{"a stretch between segments", awsDocSample + "/" + b64URLSample, e + e},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

func TestTextHighEntropyLeavesOrdinaryText(t *testing.T) {
	t.Parallel()
	tests := []string{
		"prod-api-01.westeurope.cloudapp.azure.com",
		"com.company.orders.v2.OrderProcessor",
		"https://example.invalid/api/v2/orders/12345/line-items?page=2",
		"https://example." + pathSample,
		azureID + "/providers/Microsoft.Web/sites/orders-api",
		"queue " + queueName,
		"request " + uuidSample,
		"OrderProcessingServiceV2HandlerFactory",
		hex32[:31],                          // 31 characters
		strings.Repeat("wJalrXUtnFEMIK", 3), // no digit
		strings.Repeat("0123456789", 4),     // no letter
	}
	for _, in := range tests {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextHighEntropyToolOutput checks the exemption of ADR 0012 §10: in
// tool output a 40-character hexadecimal string (a commit SHA) is kept;
// other candidates and alert payloads (no ToolOutput) are not exempt.
func TestTextHighEntropyToolOutput(t *testing.T) {
	t.Parallel()
	tool := secretfilter.Options{ToolOutput: true}
	assertText(t, "commit "+sha1Empty, "commit "+sha1Empty, tool)
	assertText(t, "commit="+sha1Empty+"=", "commit="+sha1Empty+"=", tool) // padding is not content
	assertText(t, "commit "+sha1Empty, "commit "+redacted("high_entropy"), secretfilter.Options{})
	assertText(t, "sha "+sha256Empty, "sha "+redacted("high_entropy"), tool)
	assertText(t, "sha "+sha1Empty+"0", "sha "+redacted("high_entropy"), tool) // 41 hex
	assertText(t, "key "+awsDocSample, "key "+redacted("high_entropy"), tool)
	assertText(t, "/commits/"+sha1Empty, "/commits/"+sha1Empty, tool) // ADR 0013 §1 split, still exempt
	assertText(t, "/commits/"+sha1Empty, "/commits/"+redacted("high_entropy"), secretfilter.Options{})
	// Identifiers apply only to JSON (ADR 0012 §10).
	ids := secretfilter.Options{ToolOutput: true, Identifiers: []string{"traceId"}}
	assertText(t, "traceId "+sha256Empty, "traceId "+redacted("high_entropy"), ids)
}

// TestTextStageOrderAcrossKinds checks the order of ADR 0012 §11 between
// the known formats, connection_string, secret and high_entropy.
func TestTextStageOrderAcrossKinds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"known format before secret", "password=" + awsKey, "password=" + redacted("aws_access_key")},
		{"connection string before entropy", "Server=db;Password=" + awsDocSample + ";",
			"Server=db;Password=" + redacted("connection_string") + ";"},
		{"url password before entropy", "postgres://app:" + b64URLSample + "@db/x",
			"postgres://app:" + redacted("connection_string") + "@db/x"},
		{"secret before entropy", "token: " + sha256Empty, "token: " + redacted("secret")},
		{"secret value before entropy, the rest after", "secret=abc " + hex32,
			"secret=" + redacted("secret") + " " + redacted("high_entropy")},
	}
	for _, tt := range tests {
		assertText(t, tt.in, tt.want, secretfilter.Options{})
	}
}
