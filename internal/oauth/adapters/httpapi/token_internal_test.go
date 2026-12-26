package httpapi

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// clientCredentials follows the contract of oauth.ClientCredentials: in
// particular an empty body client_secret is absent, so alongside Basic it
// leaves ViaPost false (RFC 6749 §3.1), which the domain cannot tell from
// ViaPost alone.
func TestClientCredentials(t *testing.T) {
	t.Parallel()
	basic := func(raw string) http.Header {
		return http.Header{"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte(raw))}}
	}
	tests := []struct {
		name   string
		header http.Header
		form   url.Values
		want   oauth.ClientCredentials
		status int // 0: no error
	}{
		{name: "nothing", want: oauth.ClientCredentials{}},
		{name: "public", form: url.Values{"client_id": {"id"}}, want: oauth.ClientCredentials{ID: "id"}},
		{name: "post", form: url.Values{"client_id": {"id"}, "client_secret": {"s"}},
			want: oauth.ClientCredentials{ID: "id", Secret: "s", ViaPost: true}},
		{name: "post, empty secret", form: url.Values{"client_id": {"id"}, "client_secret": {""}},
			want: oauth.ClientCredentials{ID: "id"}},
		{name: "Basic with an empty body client_secret", header: basic("id:s"),
			form: url.Values{"client_secret": {""}},
			want: oauth.ClientCredentials{ID: "id", Secret: "s", ViaBasic: true}},
		{name: "Basic and a body secret", header: basic("id:s"), form: url.Values{"client_secret": {"t"}},
			want: oauth.ClientCredentials{ID: "id", Secret: "s", ViaBasic: true, ViaPost: true}},
		{name: "Basic, form-decoded", header: basic("a%2Bb+c:x%3Ay+z"),
			want: oauth.ClientCredentials{ID: "a+b c", Secret: "x:y z", ViaBasic: true}},
		{name: "Basic, same body client_id", header: basic("id:s"), form: url.Values{"client_id": {"id"}},
			want: oauth.ClientCredentials{ID: "id", Secret: "s", ViaBasic: true}},
		{name: "Basic, other body client_id", header: basic("id:s"), form: url.Values{"client_id": {"other"}},
			status: http.StatusBadRequest},
		{name: "Basic, no colon", header: basic("ids"), status: http.StatusUnauthorized},
		{name: "Basic, bad base64", header: http.Header{"Authorization": {"Basic !!"}}, status: http.StatusUnauthorized},
		{name: "two headers", header: http.Header{"Authorization": {"Basic eDp5", "Basic eDp5"}},
			status: http.StatusBadRequest},
		{name: "Bearer ignored", header: http.Header{"Authorization": {"Bearer t"}},
			form: url.Values{"client_id": {"id"}}, want: oauth.ClientCredentials{ID: "id"}},
	}
	for _, tt := range tests {
		got, ref := clientCredentials(tt.header, tt.form)
		if tt.status != 0 {
			if ref == nil || ref.status != tt.status {
				t.Errorf("%s: error = %+v, want status %d", tt.name, ref, tt.status)
			} else if tt.status == http.StatusUnauthorized && !ref.basic {
				t.Errorf("%s: no Basic challenge", tt.name)
			}
			continue
		}
		if ref != nil || got != tt.want {
			t.Errorf("%s: = %+v, %+v; want %+v", tt.name, got, ref, tt.want)
		}
	}
}

// statusOf gives each error code of the domain the status that RFC 6749
// §5.2 and RFC 7591 §3.2.2 name for it.
func TestStatusOf(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]int{
		oauth.CodeInvalidRequest:        http.StatusBadRequest,
		oauth.CodeInvalidClient:         http.StatusUnauthorized,
		oauth.CodeInvalidGrant:          http.StatusBadRequest,
		oauth.CodeInvalidScope:          http.StatusBadRequest,
		oauth.CodeUnsupportedGrantType:  http.StatusBadRequest,
		oauth.CodeInvalidRedirectURI:    http.StatusBadRequest,
		oauth.CodeInvalidClientMetadata: http.StatusBadRequest,
		oauth.CodeServerError:           http.StatusInternalServerError,
	} {
		if got := statusOf(code); got != want {
			t.Errorf("statusOf(%q) = %d, want %d", code, got, want)
		}
	}
}
