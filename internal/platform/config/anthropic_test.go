package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The key of the api investigator and a made-up value for it (ADR 0033
// decision 3).
const (
	anthropicKeyVar   = "ANTHROPIC_API_KEY"
	validAnthropicKey = "sk-ant-test-not-a-real-key-000" //nolint:gosec // G101: visibly made up
)

// The fixed errors of ANTHROPIC_API_KEY.
const (
	anthropicKeyMissing = anthropicKeyVar + ": is required when INVESTIGATOR is api"
	anthropicKeyBad     = anthropicKeyVar + ": must start with sk-ant- and go on with 20 to 500 ASCII letters, " +
		"digits, underscores or hyphens; a subscription token (sk-ant-oat) or an admin key (sk-ant-admin) " +
		"is not accepted"
)

func TestLoadAnthropicKeyMissing(t *testing.T) {
	t.Parallel()

	loadRefused(t, map[string]string{investigatorVar: "api"}, anthropicKeyVar, anthropicKeyMissing)
	for _, mode := range []string{"", "cli"} {
		cfg, err := config.Load(env(withRequired(map[string]string{investigatorVar: mode})))
		if err != nil {
			t.Errorf("mode %q without a key: unexpected error: %v", mode, err)
			continue
		}
		if cfg.AnthropicAPIKey != (config.Secret{}) {
			t.Errorf("mode %q without a key: AnthropicAPIKey is set", mode)
		}
	}
	// An unknown mode asks for no key: only the mode is wrong.
	loadRefused(t, map[string]string{investigatorVar: "sdk"}, investigatorVar, investigatorBad)
}

// TestLoadAnthropicKey checks a set key in every mode: a good one is kept and
// a bad one is refused, also where it is not used. Each error is compared with
// its fixed phrase, so no part of a value can be in it.
func TestLoadAnthropicKey(t *testing.T) {
	t.Parallel()

	const tail = "Ex4mple_Ex4mple-Ex4m" // 20 characters, the fewest
	accepted := map[string]string{
		"made up":        validAnthropicKey,
		"20 characters":  "sk-ant-" + tail,
		"500 characters": "sk-ant-" + strings.Repeat(tail, 25),
	}
	refused := map[string]string{
		"19 characters":           "sk-ant-" + tail[:19],
		"501 characters":          "sk-ant-" + strings.Repeat(tail, 25) + "x",
		"prefix only":             "sk-ant-",
		"blank":                   " ",
		"leading blank":           " " + validAnthropicKey,
		"inner blank":             validAnthropicKey + " " + tail,
		"trailing blank":          validAnthropicKey + " ",
		"trailing line break":     validAnthropicKey + "\n",
		"non-ASCII letter":        validAnthropicKey + "é",
		"quoted":                  strconv.Quote(validAnthropicKey),
		"key of another provider": "sk-proj-" + tail,
		"upper-case prefix":       "SK-ANT-" + tail,
		"subscription token":      "sk-ant-oat01-" + tail,
		"admin key":               "sk-ant-admin01-" + tail,
	}
	for _, mode := range []string{"", "cli", "api"} {
		for name, key := range accepted {
			t.Run("mode "+strconv.Quote(mode)+" accepts "+name, func(t *testing.T) {
				t.Parallel()
				cfg, err := config.Load(env(withRequired(map[string]string{investigatorVar: mode, anthropicKeyVar: key})))
				if err != nil {
					t.Fatalf("Load: unexpected error: %v", err)
				}
				if got := cfg.AnthropicAPIKey.Reveal(); got != key {
					t.Errorf("AnthropicAPIKey = %q, want %q", got, key)
				}
				if cfg.Investigator != mode {
					t.Errorf("Investigator = %q, want %q", cfg.Investigator, mode)
				}
			})
		}
		for name, key := range refused {
			t.Run("mode "+strconv.Quote(mode)+" refuses "+name, func(t *testing.T) {
				t.Parallel()
				loadRefused(t, map[string]string{investigatorVar: mode, anthropicKeyVar: key}, anthropicKeyVar, anthropicKeyBad)
			})
		}
	}
}

// TestAnthropicKeyNeverPrinted checks that the key never comes out of the
// configuration through fmt, JSON or LogAttrs.
func TestAnthropicKeyNeverPrinted(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(map[string]string{
		investigatorVar: "api", anthropicKeyVar: validAnthropicKey,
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

	for name, out := range map[string]string{
		"fmt":      fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		"json":     string(jsonCfg),
		"log line": logLine.String(),
	} {
		if strings.Contains(out, "not-a-real-key") {
			t.Errorf("%s output holds the Anthropic key: %s", name, out)
		}
	}
}
