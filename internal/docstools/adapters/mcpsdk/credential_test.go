package mcpsdk_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
)

// synthetic returns a 43-character base64url value made of c that decodes
// canonically to 32 bytes ("A" leaves the unused low bits zero). It is a
// test value, never a real token.
func synthetic(c byte) string {
	return strings.Repeat(string(c), 42) + "A"
}

// Synthetic credentials of the right shapes.
var (
	testToken = synthetic('t')
	testKey   = "oc_" + synthetic('k')
)

func TestParseCredential(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		header  http.Header
		want    mcpsdk.Credential
		present bool
		refused bool
	}{
		{name: "none", header: http.Header{}},
		{name: "unrelated header", header: http.Header{"Cookie": {"a=b"}}},
		{name: "bearer token", header: http.Header{"Authorization": {"Bearer " + testToken}},
			want: mcpsdk.Credential{Kind: mcpsdk.CredToken, Value: testToken}, present: true},
		{name: "bearer lower case", header: http.Header{"Authorization": {"bearer " + testToken}},
			want: mcpsdk.Credential{Kind: mcpsdk.CredToken, Value: testToken}, present: true},
		{name: "bearer mixed case", header: http.Header{"Authorization": {"bEaReR " + testToken}},
			want: mcpsdk.Credential{Kind: mcpsdk.CredToken, Value: testToken}, present: true},
		{name: "bearer key", header: http.Header{"Authorization": {"Bearer " + testKey}},
			want: mcpsdk.Credential{Kind: mcpsdk.CredKey, Value: testKey}, present: true},
		{name: "x-api-key key", header: http.Header{"X-Api-Key": {testKey}},
			want: mcpsdk.Credential{Kind: mcpsdk.CredKey, Value: testKey}, present: true},
		{name: "both headers", header: http.Header{"Authorization": {"Bearer " + testToken}, "X-Api-Key": {testKey}},
			present: true, refused: true},
		{name: "both headers same key", header: http.Header{"Authorization": {"Bearer " + testKey}, "X-Api-Key": {testKey}},
			present: true, refused: true},
		{name: "authorization repeated", header: http.Header{"Authorization": {"Bearer " + testToken, "Bearer " + testToken}},
			present: true, refused: true},
		{name: "x-api-key repeated", header: http.Header{"X-Api-Key": {testKey, testKey}},
			present: true, refused: true},
		{name: "basic scheme", header: http.Header{"Authorization": {"Basic " + testToken}},
			present: true, refused: true},
		{name: "bearer without value", header: http.Header{"Authorization": {"Bearer"}},
			present: true, refused: true},
		{name: "bearer two spaces", header: http.Header{"Authorization": {"Bearer  " + testToken}},
			present: true, refused: true},
		{name: "bearer trailing space", header: http.Header{"Authorization": {"Bearer " + testToken + " "}},
			present: true, refused: true},
		{name: "empty authorization", header: http.Header{"Authorization": {""}},
			present: true, refused: true},
		{name: "empty x-api-key", header: http.Header{"X-Api-Key": {""}},
			present: true, refused: true},
		{name: "token in x-api-key", header: http.Header{"X-Api-Key": {testToken}},
			present: true, refused: true},
		{name: "token 42 characters", header: http.Header{"Authorization": {"Bearer " + testToken[:42]}},
			present: true, refused: true},
		{name: "token 44 characters", header: http.Header{"Authorization": {"Bearer " + testToken + "A"}},
			present: true, refused: true},
		{name: "token not canonical", header: http.Header{"Authorization": {"Bearer " + testToken[:42] + "B"}},
			present: true, refused: true},
		{name: "key 42 characters", header: http.Header{"X-Api-Key": {testKey[:len(testKey)-1]}},
			present: true, refused: true},
		{name: "key 44 characters", header: http.Header{"X-Api-Key": {testKey + "A"}},
			present: true, refused: true},
		{name: "key other prefix", header: http.Header{"X-Api-Key": {"ok_" + testToken}},
			present: true, refused: true},
		{name: "bearer key 44 characters", header: http.Header{"Authorization": {"Bearer " + testKey + "A"}},
			present: true, refused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, present, err := mcpsdk.ParseCredential(tt.header)
			if present != tt.present {
				t.Errorf("present = %v, want %v", present, tt.present)
			}
			if (err != nil) != tt.refused {
				t.Fatalf("err = %v, want refused %v", err, tt.refused)
			}
			if got != tt.want {
				t.Errorf("credential kind = %v, want %v (values equal: %v)", got.Kind, tt.want.Kind, got.Value == tt.want.Value)
			}
			if err != nil {
				for _, v := range []string{testToken, testKey} {
					if strings.Contains(err.Error(), v) {
						t.Errorf("error text holds the credential")
					}
				}
			}
		})
	}
}

// TestParseCredentialIgnoresQuery checks that a credential in the query
// string is never read: ParseCredential sees only headers, and a request
// whose URL carries one has none.
func TestParseCredentialIgnoresQuery(t *testing.T) {
	t.Parallel()

	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"https://ops.example.test/mcp?access_token="+testToken+"&api_key="+testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, present, err := mcpsdk.ParseCredential(r.Header); present || err != nil {
		t.Errorf("ParseCredential = present %v, err %v; want none", present, err)
	}
}

// TestCredentialNeverPrintsValue checks that formatting or logging a
// Credential shows its kind only.
func TestCredentialNeverPrintsValue(t *testing.T) {
	t.Parallel()

	c := mcpsdk.Credential{Kind: mcpsdk.CredKey, Value: testKey}
	var logged strings.Builder
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "cred", c)
	for _, s := range []string{fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s", c, c, c, c), logged.String()} {
		if strings.Contains(s, testKey) {
			t.Errorf("formatted credential %q holds the value", s)
		}
		if !strings.Contains(s, "api_key") {
			t.Errorf("formatted credential %q does not name its kind", s)
		}
	}
}

func TestCallerFrom(t *testing.T) {
	t.Parallel()

	if _, ok := mcpsdk.CallerFrom(context.Background()); ok {
		t.Error("CallerFrom(empty context) = ok, want none")
	}
}
