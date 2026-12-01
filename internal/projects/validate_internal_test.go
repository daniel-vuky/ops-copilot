package projects

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// invalidEntry returns the Entry of err when it is an *InvalidError for
// field.
func invalidEntry(t *testing.T, err error, field string) string {
	t.Helper()
	var inv *InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("err = %v, want *InvalidError", err)
	}
	if inv.Field != field {
		t.Errorf("Field = %q, want %q", inv.Field, field)
	}
	if inv.Reason == "" {
		t.Errorf("InvalidError %q has no reason", inv.Entry)
	}
	return inv.Entry
}

// many returns n distinct values made by format with 0..n-1.
func many(format string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(format, i)
	}
	return out
}

func TestASCIIFold(t *testing.T) {
	tests := []struct{ in, want string }{
		{"App", "app"},
		{"ORDERS-API", "orders-api"},
		{"Ä", "Ä"},
		{"äBC", "äbc"},
		{"İ", "İ"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := asciiFold(tt.in); got != tt.want {
			t.Errorf("asciiFold(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCutEntry(t *testing.T) {
	tests := []struct{ in, want string }{
		{"short", "short"},
		{strings.Repeat("x", 256), strings.Repeat("x", 256)},
		{strings.Repeat("x", 300), strings.Repeat("x", 256)},
		// "a" then 2-byte runes: byte 256 starts in the middle of a rune.
		{"a" + strings.Repeat("ü", 200), "a" + strings.Repeat("ü", 127)},
	}
	for _, tt := range tests {
		got := cutEntry(tt.in)
		if got != tt.want || !utf8.ValidString(got) {
			t.Errorf("cutEntry(%d bytes) = %d bytes, want %d", len(tt.in), len(got), len(tt.want))
		}
	}
	inv := NewInvalidError(FieldName, strings.Repeat("y", 1000), "r")
	dup := NewDuplicateError(FieldName, strings.Repeat("y", 1000), "P")
	if len(inv.Entry) != MaxEntryBytes || len(dup.Entry) != MaxEntryBytes {
		t.Errorf("Entry lengths = %d, %d, want %d", len(inv.Entry), len(dup.Entry), MaxEntryBytes)
	}
}

func TestCleanCoreName(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		invalid bool
	}{
		{"trimmed", "  Orders  ", "Orders", false},
		{"unicode", "Bestellungen Ä", "Bestellungen Ä", false},
		{"100 characters", strings.Repeat("é", 100), strings.Repeat("é", 100), false},
		{"empty", "", "", true},
		{"blank", " \t ", "", true},
		{"101 characters", strings.Repeat("é", 101), "", true},
		{"control", "Ord\x07ers", "", true},
		{"newline inside", "Ord\ners", "", true},
		{"format", "Ord\u200bers", "", true},
		{"line separator", "Ord\u2028ers", "", true},
		{"paragraph separator", "Ord\u2029ers", "", true},
		{"invalid UTF-8", "Ord\xffers", "", true},
		{"Unassigned", "Unassigned", "", true},
		{"Unassigned other case", "uNASSIGNED", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cleanCore(Core{Name: tt.in})
			if tt.invalid {
				invalidEntry(t, err, FieldName)
				return
			}
			if err != nil {
				t.Fatalf("cleanCore: %v", err)
			}
			if got.Name != tt.want {
				t.Errorf("Name = %q, want %q", got.Name, tt.want)
			}
		})
	}
}

func TestCleanNewRelicApps(t *testing.T) {
	tests := []struct {
		name      string
		in        []string
		want      []string
		wantEntry string
		invalid   bool
	}{
		{"nil is empty", nil, []string{}, "", false},
		{"trimmed", []string{" orders-api ", "billing worker"}, []string{"orders-api", "billing worker"}, "", false},
		{"ASCII case collapsed, first kept", []string{"App", "app", "APP"}, []string{"App"}, "", false},
		{"non-ASCII case kept apart", []string{"Ä", "ä"}, []string{"Ä", "ä"}, "", false},
		{"collapsed after trim", []string{"app", " APP "}, []string{"app"}, "", false},
		{"255 characters", []string{strings.Repeat("ü", 255)}, []string{strings.Repeat("ü", 255)}, "", false},
		{"empty", []string{"ok", "  "}, nil, "", true},
		{"256 characters, Entry cut", []string{strings.Repeat("ü", 256)}, nil, strings.Repeat("ü", 128), true},
		{"control", []string{"a\tb"}, nil, "a\tb", true},
		{"format", []string{"a\u202eb"}, nil, "a\u202eb", true},
		{"line separator", []string{"a\u2028b"}, nil, "a\u2028b", true},
		{"paragraph separator", []string{"a\u2029b"}, nil, "a\u2029b", true},
		{"51 entries", many("app-%d", 51), nil, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cleanCore(Core{Name: "Orders", NewRelicApps: tt.in})
			if tt.invalid {
				if e := invalidEntry(t, err, FieldNewRelicApps); e != tt.wantEntry {
					t.Errorf("Entry = %q, want %q", e, tt.wantEntry)
				}
				return
			}
			if err != nil {
				t.Fatalf("cleanCore: %v", err)
			}
			if !slices.Equal(got.NewRelicApps, tt.want) || got.NewRelicApps == nil {
				t.Errorf("NewRelicApps = %#v, want %#v", got.NewRelicApps, tt.want)
			}
		})
	}
}

func TestFiftyAfterCollapse(t *testing.T) {
	in := append(many("app-%d", 50), "APP-0", "App-1")
	got, err := cleanCore(Core{Name: "Orders", NewRelicApps: in})
	if err != nil {
		t.Fatalf("cleanCore: %v", err)
	}
	if len(got.NewRelicApps) != 50 {
		t.Errorf("len = %d, want 50", len(got.NewRelicApps))
	}
}

func TestCleanResourceGroups(t *testing.T) {
	valid := []string{
		"rg-orders-prod",
		"RG_Orders.(eu)",
		"Gruppe-Ä1",
		"日本語",
		strings.Repeat("a", 90),
	}
	got, err := cleanCore(Core{Name: "Orders", ResourceGroups: valid})
	if err != nil {
		t.Fatalf("cleanCore: %v", err)
	}
	if !slices.Equal(got.ResourceGroups, valid) {
		t.Errorf("ResourceGroups = %#v, want %#v", got.ResourceGroups, valid)
	}

	got, err = cleanCore(Core{Name: "Orders", ResourceGroups: []string{"RG-A", "rg-a", "Ä", "ä"}})
	if err != nil {
		t.Fatalf("cleanCore: %v", err)
	}
	if want := []string{"RG-A", "Ä", "ä"}; !slices.Equal(got.ResourceGroups, want) {
		t.Errorf("ResourceGroups = %#v, want %#v", got.ResourceGroups, want)
	}

	invalid := []string{
		"",
		"ends.with.dot.",
		"has space",
		"slash/inside",
		"colon:inside",
		"emoji🙂",
		strings.Repeat("a", 91),
	}
	for _, in := range invalid {
		_, err := cleanCore(Core{Name: "Orders", ResourceGroups: []string{in}})
		if e := invalidEntry(t, err, FieldResourceGroups); e != in {
			t.Errorf("Entry for %q = %q", in, e)
		}
	}
	_, err = cleanCore(Core{Name: "Orders", ResourceGroups: many("rg-%d", 51)})
	invalidEntry(t, err, FieldResourceGroups)
}

func TestCleanRepositories(t *testing.T) {
	valid := []string{
		"acme/orders",
		"acme/platform/orders-api",
		"Acme.Corp/orders_v2",
		"a/b",
		"acme/..hidden",
		strings.Repeat("a", 127) + "/" + strings.Repeat("b", 127),
	}
	got, err := cleanRepositories(valid)
	if err != nil {
		t.Fatalf("cleanRepositories: %v", err)
	}
	if !slices.Equal(got, valid) {
		t.Errorf("got %#v, want %#v", got, valid)
	}

	got, err = cleanRepositories([]string{"acme/orders", " acme/orders ", "Acme/Orders"})
	if err != nil {
		t.Fatalf("cleanRepositories: %v", err)
	}
	if want := []string{"acme/orders", "Acme/Orders"}; !slices.Equal(got, want) {
		t.Errorf("exact collapse: got %#v, want %#v", got, want)
	}

	if got, err := cleanRepositories(nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nil: got %#v, %v; want empty", got, err)
	}

	invalid := []string{
		"",
		"orders",
		"/acme/orders",
		"acme/orders/",
		"acme//orders",
		"acme/./orders",
		"acme/../orders",
		"../orders",
		"acme/..",
		"acme/or ders",
		"acme/orders?x",
		"acme/ördérs",
		"acme\\orders",
		strings.Repeat("a", 128) + "/" + strings.Repeat("b", 127),
	}
	for _, in := range invalid {
		_, err := cleanRepositories([]string{in})
		if e := invalidEntry(t, err, FieldRepositories); e != in {
			t.Errorf("Entry for %q = %q", in, e)
		}
	}
	_, err = cleanRepositories(many("acme/repo-%d", 51))
	invalidEntry(t, err, FieldRepositories)
}

func TestCleanRecipients(t *testing.T) {
	receives := func(email string) bool {
		return email == "ops@example.com" || strings.HasSuffix(email, "@example.org")
	}
	got, err := cleanRecipients([]string{" Ops@Example.com ", "ops@example.com", "dev@EXAMPLE.org"}, receives)
	if err != nil {
		t.Fatalf("cleanRecipients: %v", err)
	}
	if want := []string{"ops@example.com", "dev@example.org"}; !slices.Equal(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}

	if got, err := cleanRecipients(nil, receives); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nil: got %#v, %v; want empty", got, err)
	}

	tests := []struct{ in, entry string }{
		{"not-an-email", "not-an-email"},
		{"", ""},
		{" stranger@example.net ", "stranger@example.net"},
		{"ops@example.com.", "ops@example.com."},
	}
	for _, tt := range tests {
		_, err := cleanRecipients([]string{"ops@example.com", tt.in}, receives)
		if e := invalidEntry(t, err, FieldRecipients); e != tt.entry {
			t.Errorf("Entry for %q = %q, want %q", tt.in, e, tt.entry)
		}
	}

	_, err = cleanRecipients(many("p%d@example.org", 51), receives)
	invalidEntry(t, err, FieldRecipients)

	// A nil check admits no one.
	_, err = cleanRecipients([]string{"ops@example.com"}, nil)
	invalidEntry(t, err, FieldRecipients)
}
