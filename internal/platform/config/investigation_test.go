package config_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The investigation variables of ADR 0024 decisions 3 and 4.
const (
	investigatorVar = "INVESTIGATOR"
	modelVar        = "MODEL"
	concurrencyVar  = "INVESTIGATION_CONCURRENCY"
	maxTokensVar    = "INVESTIGATION_MAX_TOKENS"
	maxTurnsVar     = "INVESTIGATION_MAX_TURNS"
	maxMinutesVar   = "INVESTIGATION_MAX_MINUTES"

	defaultModel = "claude-opus-5-5"
)

// The fixed errors of the investigation variables. A refused value is
// reported with exactly one of them, so no error can hold the value.
const (
	investigatorBad = investigatorVar + ": must be cli, api or empty"
	modelBad        = modelVar + ": must be 1 to 64 lower-case ASCII letters, digits, dots or hyphens, " +
		"starting with a letter"
	concurrencyBad = concurrencyVar + ": must be a whole number from 1 to 4 with no leading zero"
	maxTokensBad   = maxTokensVar + ": must be a whole number from 1000 to 2000000 with no leading zero"
	maxTurnsBad    = maxTurnsVar + ": must be a whole number from 1 to 200 with no leading zero"
	maxMinutesBad  = maxMinutesVar + ": must be a whole number from 1 to 60 with no leading zero"
)

// loadRefused loads with over and checks that Load fails with exactly the
// one error want, as a *VarError named name, and returns no configuration.
func loadRefused(t *testing.T, over map[string]string, name, want string) {
	t.Helper()
	cfg, err := config.Load(env(withRequired(over)))
	if err == nil {
		t.Fatalf("Load: want error %q, got nil (config %+v)", want, cfg)
	}
	if err.Error() != want {
		t.Errorf("error = %q, want exactly %q", err, want)
	}
	if varError(err, name) == nil {
		t.Errorf("error %q holds no *VarError for %s", err, name)
	}
	if cfg.Investigator != "" || cfg.Model != "" || cfg.InvestigationConcurrency != 0 {
		t.Errorf("Load returned a configuration with an error: %+v", cfg)
	}
}

func TestInvestigationDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.Investigator != "" {
		t.Errorf("Investigator = %q, want \"\" (off)", cfg.Investigator)
	}
	if cfg.Model != defaultModel {
		t.Errorf("Model = %q, want %q", cfg.Model, defaultModel)
	}
	if cfg.InvestigationConcurrency != 2 {
		t.Errorf("InvestigationConcurrency = %d, want 2", cfg.InvestigationConcurrency)
	}
	if cfg.InvestigationMaxTokens != 200000 {
		t.Errorf("InvestigationMaxTokens = %d, want 200000", cfg.InvestigationMaxTokens)
	}
	if cfg.InvestigationMaxTurns != 30 {
		t.Errorf("InvestigationMaxTurns = %d, want 30", cfg.InvestigationMaxTurns)
	}
	if cfg.InvestigationMaxMinutes != 10 {
		t.Errorf("InvestigationMaxMinutes = %d, want 10", cfg.InvestigationMaxMinutes)
	}
}

func TestInvestigatorMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"cli", "api", ""} {
		t.Run("accepts "+strconv.Quote(mode), func(t *testing.T) {
			t.Parallel()
			// The key is required for api and not used in the other modes.
			cfg, err := config.Load(env(withRequired(map[string]string{
				investigatorVar: mode, anthropicKeyVar: validAnthropicKey,
			})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.Investigator != mode {
				t.Errorf("Investigator = %q, want %q", cfg.Investigator, mode)
			}
		})
	}
	for _, raw := range []string{"CLI", "claude", " cli", "cli ", "api\n", "off", "Api"} {
		t.Run("refuses "+strconv.Quote(raw), func(t *testing.T) {
			t.Parallel()
			loadRefused(t, map[string]string{investigatorVar: raw}, investigatorVar, investigatorBad)
		})
	}
}

func TestModelPattern(t *testing.T) {
	t.Parallel()

	for _, model := range []string{
		"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5.5", "c", strings.Repeat("c", 64),
	} {
		t.Run("accepts "+strconv.Quote(model), func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{modelVar: model})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.Model != model {
				t.Errorf("Model = %q, want %q", cfg.Model, model)
			}
		})
	}
	for _, raw := range []string{
		"Claude-x", "1claude", "claude_x", strings.Repeat("c", 65), "claude opus",
		"-claude", ".claude", "claude-opus-5-5\n", "claude/opus", "clåude",
	} {
		t.Run("refuses "+strconv.Quote(raw), func(t *testing.T) {
			t.Parallel()
			loadRefused(t, map[string]string{modelVar: raw}, modelVar, modelBad)
		})
	}
}

func TestInvestigationBounds(t *testing.T) {
	t.Parallel()

	vars := []struct {
		name        string
		lo, hi, def int64
		bad         string
		get         func(config.Config) int64
	}{
		{concurrencyVar, 1, 4, 2, concurrencyBad,
			func(c config.Config) int64 { return int64(c.InvestigationConcurrency) }},
		{maxTokensVar, 1000, 2000000, 200000, maxTokensBad,
			func(c config.Config) int64 { return c.InvestigationMaxTokens }},
		{maxTurnsVar, 1, 200, 30, maxTurnsBad,
			func(c config.Config) int64 { return int64(c.InvestigationMaxTurns) }},
		{maxMinutesVar, 1, 60, 10, maxMinutesBad,
			func(c config.Config) int64 { return int64(c.InvestigationMaxMinutes) }},
	}
	for _, v := range vars {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			for _, n := range []int64{v.lo, v.hi, v.def} {
				raw := strconv.FormatInt(n, 10)
				cfg, err := config.Load(env(withRequired(map[string]string{v.name: raw})))
				if err != nil {
					t.Errorf("%s=%q: unexpected error: %v", v.name, raw, err)
					continue
				}
				if got := v.get(cfg); got != n {
					t.Errorf("%s=%q: got %d, want %d", v.name, raw, got, n)
				}
			}
			def := strconv.FormatInt(v.def, 10)
			for _, raw := range []string{
				strconv.FormatInt(v.lo-1, 10), strconv.FormatInt(v.hi+1, 10),
				"abc", "+" + def, "0" + def, "-" + def, " " + def, def + " ", def + "\n",
				def + ".0", "1e3", "0x10", "99999999999999999999",
			} {
				loadRefused(t, map[string]string{v.name: raw}, v.name, v.bad)
			}
		})
	}
}

// TestInvestigationErrorsInOrder checks that the investigation variables
// are reported after the earlier ones, in the order of Load's comment.
func TestInvestigationErrorsInOrder(t *testing.T) {
	t.Parallel()

	_, err := config.Load(env(withRequired(map[string]string{
		"ZERO_WIRE_ENABLED": "maybe",
		investigatorVar:     "claude",
		modelVar:            "Claude",
		concurrencyVar:      "5",
		maxTokensVar:        "999",
		maxTurnsVar:         "0",
		maxMinutesVar:       "61",
		anthropicKeyVar:     "sk-ant-short",
	})))
	if err == nil {
		t.Fatal("Load: want an error, got nil")
	}
	want := []string{
		"ZERO_WIRE_ENABLED: must be true or false",
		investigatorBad, modelBad, concurrencyBad, maxTokensBad, maxTurnsBad, maxMinutesBad,
		anthropicKeyBad,
	}
	if got := strings.Split(err.Error(), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("error lines = %q, want %q", got, want)
	}
}

func TestLogAttrsInvestigation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want map[string]string
	}{
		{
			name: "off",
			env:  nil,
			want: map[string]string{
				"investigator": "off", "model": defaultModel, "investigation_concurrency": "2",
				"investigation_retention_days": "90",
			},
		},
		{
			name: "api",
			env: map[string]string{
				investigatorVar: "api", anthropicKeyVar: validAnthropicKey,
				modelVar: "claude-sonnet-5-5", concurrencyVar: "4",
				maxTokensVar: "1234567", maxTurnsVar: "177", maxMinutesVar: "59",
			},
			want: map[string]string{
				"investigator": "api", "model": "claude-sonnet-5-5", "investigation_concurrency": "4",
				"investigation_retention_days": "90",
			},
		},
		{
			name: "cli",
			env:  map[string]string{investigatorVar: "cli"},
			want: map[string]string{
				"investigator": "cli", "model": defaultModel, "investigation_concurrency": "2",
				"investigation_retention_days": "90",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(tt.env)))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			got := map[string]string{}
			for _, a := range cfg.LogAttrs() {
				if a.Key == "model" || strings.HasPrefix(a.Key, "investigat") {
					got[a.Key] = a.Value.String()
				}
			}
			if len(got) != len(tt.want) {
				t.Errorf("investigation attributes = %v, want exactly %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}
