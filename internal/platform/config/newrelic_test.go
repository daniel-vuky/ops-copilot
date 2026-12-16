package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The New Relic variables and made-up values for them (ADR 0022 decision 8).
const (
	nrKeyVar     = "NEW_RELIC_USER_API_KEY"
	nrAccountVar = "NEW_RELIC_ACCOUNT_ID"
	nrRegionVar  = "NEW_RELIC_REGION"

	// validNRTail is 20 letters and digits, the fewest a key may have after
	// its prefix.
	validNRTail    = "Ex4mpleEx4mpleEx4mpl"
	validNRKey     = "NRAK-" + validNRTail
	validNRAccount = "7654321"
)

// The fixed errors of the New Relic variables.
const (
	nrKeyMissing     = nrKeyVar + ": is required when another NEW_RELIC_ variable is set"
	nrAccountMissing = nrAccountVar + ": is required when another NEW_RELIC_ variable is set"
	nrKeyBad         = nrKeyVar + ": must be a New Relic user key: NRAK- and at least 20 ASCII letters or digits"
	nrAccountBad     = nrAccountVar + ": must be a whole number from 1 to 2147483647 with no leading zero"
	nrRegionBad      = nrRegionVar + ": must be us, eu or jp"
)

func TestLoadNewRelicUnset(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.NewRelicConfigured() {
		t.Error("NewRelicConfigured() = true, want false")
	}
	if cfg.NewRelicUserAPIKey != (config.Secret{}) || cfg.NewRelicAccountID != 0 || cfg.NewRelicRegion != "" {
		t.Errorf("New Relic fields set with no NEW_RELIC_ variable: %+v", cfg)
	}
}

func TestLoadNewRelicAccepted(t *testing.T) {
	t.Parallel()

	longKey := validNRKey + strings.Repeat("Z9", 40)
	tests := []struct {
		name                 string
		key, account, region string
		wantAccount          int64
		wantRegion           string
	}{
		{"region defaults to us", validNRKey, validNRAccount, "", 7654321, "us"},
		{"us", validNRKey, validNRAccount, "us", 7654321, "us"},
		{"eu", validNRKey, validNRAccount, "eu", 7654321, "eu"},
		{"jp", validNRKey, validNRAccount, "jp", 7654321, "jp"},
		{"upper-case US", validNRKey, validNRAccount, "US", 7654321, "us"},
		{"mixed-case Eu", validNRKey, validNRAccount, "Eu", 7654321, "eu"},
		{"mixed-case jP", validNRKey, validNRAccount, "jP", 7654321, "jp"},
		{"smallest account", validNRKey, "1", "", 1, "us"},
		{"largest account", validNRKey, "2147483647", "", 2147483647, "us"},
		{"long key", longKey, validNRAccount, "", 7654321, "us"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{
				nrKeyVar: tt.key, nrAccountVar: tt.account, nrRegionVar: tt.region,
			})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !cfg.NewRelicConfigured() {
				t.Error("NewRelicConfigured() = false, want true")
			}
			if got := cfg.NewRelicUserAPIKey.Reveal(); got != tt.key {
				t.Errorf("NewRelicUserAPIKey = %q, want %q", got, tt.key)
			}
			if cfg.NewRelicAccountID != tt.wantAccount {
				t.Errorf("NewRelicAccountID = %d, want %d", cfg.NewRelicAccountID, tt.wantAccount)
			}
			if cfg.NewRelicRegion != tt.wantRegion {
				t.Errorf("NewRelicRegion = %q, want %q", cfg.NewRelicRegion, tt.wantRegion)
			}
		})
	}
}

// TestLoadNewRelicRejected compares each error with its fixed phrase, so no
// part of a value can be in it, and checks that nothing else is reported.
func TestLoadNewRelicRejected(t *testing.T) {
	t.Parallel()

	key := func(v string) map[string]string {
		return map[string]string{nrKeyVar: v, nrAccountVar: validNRAccount}
	}
	account := func(v string) map[string]string {
		return map[string]string{nrKeyVar: validNRKey, nrAccountVar: v}
	}
	region := func(v string) map[string]string {
		return map[string]string{nrKeyVar: validNRKey, nrAccountVar: validNRAccount, nrRegionVar: v}
	}
	tests := []struct {
		name string
		env  map[string]string
		want []string // the whole error, line by line
	}{
		{"region alone", map[string]string{nrRegionVar: "eu"}, []string{nrKeyMissing, nrAccountMissing}},
		{"key alone", map[string]string{nrKeyVar: validNRKey}, []string{nrAccountMissing}},
		{"account alone", map[string]string{nrAccountVar: validNRAccount}, []string{nrKeyMissing}},
		{"no account", map[string]string{nrKeyVar: validNRKey, nrRegionVar: "eu"}, []string{nrAccountMissing}},
		{"no key", map[string]string{nrAccountVar: validNRAccount, nrRegionVar: "eu"}, []string{nrKeyMissing}},

		{"key without prefix", key(validNRTail + validNRTail), []string{nrKeyBad}},
		{"key with another prefix", key("NRII-" + validNRTail), []string{nrKeyBad}},
		{"key with lower-case prefix", key("nrak-" + validNRTail), []string{nrKeyBad}},
		{"key with 19 characters", key("NRAK-" + validNRTail[:19]), []string{nrKeyBad}},
		{"key blank", key(" "), []string{nrKeyBad}},
		{"key with leading blank", key(" " + validNRKey), []string{nrKeyBad}},
		{"key with trailing blank", key(validNRKey + " "), []string{nrKeyBad}},
		{"key with inner blank", key(validNRKey + " " + validNRTail), []string{nrKeyBad}},
		{"key with trailing newline", key(validNRKey + "\n"), []string{nrKeyBad}},
		{"key with hyphen in tail", key(validNRKey + "-" + validNRTail), []string{nrKeyBad}},
		{"key with non-ASCII letter", key(validNRKey + "é"), []string{nrKeyBad}},

		{"account 0", account("0"), []string{nrAccountBad}},
		{"account negative", account("-1"), []string{nrAccountBad}},
		{"account signed", account("+1"), []string{nrAccountBad}},
		{"account with leading zero", account("01"), []string{nrAccountBad}},
		{"account above the limit", account("2147483648"), []string{nrAccountBad}},
		{"account beyond int64", account("98765432109876543210"), []string{nrAccountBad}},
		{"account with fraction", account("1.5"), []string{nrAccountBad}},
		{"account with leading blank", account(" 1"), []string{nrAccountBad}},
		{"account with trailing newline", account("1\n"), []string{nrAccountBad}},
		{"account with separator", account("1_000"), []string{nrAccountBad}},
		{"account not a number", account("acme"), []string{nrAccountBad}},
		{"account in other digits", account("١٢٣"), []string{nrAccountBad}},

		{"region unknown", region("mars"), []string{nrRegionBad}},
		{"region with blank", region(" eu"), []string{nrRegionBad}},
		{"region with trailing newline", region("eu\n"), []string{nrRegionBad}},

		{
			"all bad",
			map[string]string{nrKeyVar: "NRAK-short", nrAccountVar: "0", nrRegionVar: "mars"},
			[]string{nrKeyBad, nrAccountBad, nrRegionBad},
		},
		{
			"bad region alone",
			map[string]string{nrRegionVar: "mars"},
			[]string{nrKeyMissing, nrAccountMissing, nrRegionBad},
		},
		{
			"bad key without account",
			map[string]string{nrKeyVar: "NRAK-short"},
			[]string{nrKeyBad, nrAccountMissing},
		},
		{
			"after ZERO_WIRE_ENABLED",
			map[string]string{
				"ZERO_WIRE_ENABLED": "maybe", nrKeyVar: "NRAK-short", nrAccountVar: "0", nrRegionVar: "mars",
			},
			[]string{"ZERO_WIRE_ENABLED: must be true or false", nrKeyBad, nrAccountBad, nrRegionBad},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(tt.env)))
			if err == nil {
				t.Fatal("Load: want an error, got nil")
			}
			if want := strings.Join(tt.want, "\n"); err.Error() != want {
				t.Errorf("error = %q, want the fixed text %q", err, want)
			}
			for _, line := range tt.want {
				name, _, _ := strings.Cut(line, ":")
				if varError(err, name) == nil {
					t.Errorf("error %q has no *VarError for %s", err, name)
				}
			}
			if cfg.NewRelicConfigured() {
				t.Error("NewRelicConfigured() = true after an error, want false")
			}
		})
	}
}

// TestNewRelicNeverPrinted checks that the user key never comes out of the
// configuration through fmt, JSON or LogAttrs, and that LogAttrs says only
// whether New Relic is configured.
func TestNewRelicNeverPrinted(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(map[string]string{
		nrKeyVar: validNRKey, nrAccountVar: validNRAccount, nrRegionVar: "jp",
	})))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	jsonCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg): %v", err)
	}
	var logLine bytes.Buffer
	slog.New(slog.NewJSONHandler(&logLine, nil)).LogAttrs(t.Context(), slog.LevelInfo,
		"config loaded", cfg.LogAttrs()...)

	outputs := map[string]string{
		"fmt":      fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		"json":     string(jsonCfg),
		"log line": logLine.String(),
	}
	for name, out := range outputs {
		if strings.Contains(out, validNRTail) {
			t.Errorf("%s output holds the New Relic key: %s", name, out)
		}
	}

	configured := ""
	for _, a := range cfg.LogAttrs() {
		v := a.Value.String()
		if a.Key == "new_relic_configured" {
			configured = v
			continue
		}
		if strings.Contains(a.Key, "new_relic") || v == validNRAccount || v == "jp" {
			t.Errorf("LogAttrs holds %s = %q, want only new_relic_configured for New Relic", a.Key, v)
		}
	}
	if configured != "true" {
		t.Errorf("new_relic_configured = %q, want true", configured)
	}
}
