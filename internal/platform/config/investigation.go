package config

import (
	"regexp"
	"strconv"
)

// Investigator modes of ADR 0024 decision 3. "" means no investigator.
const (
	investigatorCLI = "cli"
	investigatorAPI = "api"
)

// defaultModel is the model of ADR 0024 decision 3.
const defaultModel = "claude-opus-5-5"

// Defaults and bounds of the investigation variables (ADR 0024 decision 4).
const (
	defaultInvestigationConcurrency = 2
	minInvestigationConcurrency     = 1
	maxInvestigationConcurrency     = 4
	defaultInvestigationMaxTokens   = 200_000
	minInvestigationMaxTokens       = 1_000
	maxInvestigationMaxTokens       = 2_000_000
	defaultInvestigationMaxTurns    = 30
	minInvestigationMaxTurns        = 1
	maxInvestigationMaxTurns        = 200
	defaultInvestigationMaxMinutes  = 10
	minInvestigationMaxMinutes      = 1
	maxInvestigationMaxMinutes      = 60
)

// modelPattern is the MODEL of ADR 0024 decision 3: 1 to 64 lower-case ASCII
// letters, digits, dots and hyphens, starting with a letter. Without the m
// flag, $ matches at the end of the text only, so a trailing newline is
// refused.
var modelPattern = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,63}$`)

// Fixed error reasons for the investigation variables. Like the others, they
// never contain the raw value.
const (
	reasonInvestigator = "must be cli, api or empty"
	reasonModel        = "must be 1 to 64 lower-case ASCII letters, digits, dots or hyphens, starting with a letter"
	reasonConcurrency  = "must be a whole number from 1 to 4 with no leading zero"
	reasonMaxTokens    = "must be a whole number from 1000 to 2000000 with no leading zero"
	reasonMaxTurns     = "must be a whole number from 1 to 200 with no leading zero"
	reasonMaxMinutes   = "must be a whole number from 1 to 60 with no leading zero"
)

// parseInvestigation reads the investigation variables of ADR 0024 decisions
// 3 and 4 into cfg and returns their errors in the order INVESTIGATOR, MODEL,
// INVESTIGATION_CONCURRENCY, INVESTIGATION_MAX_TOKENS,
// INVESTIGATION_MAX_TURNS, INVESTIGATION_MAX_MINUTES. Each unset variable
// takes its default.
func parseInvestigation(getenv func(string) string, cfg *Config) []error {
	var errs []error

	switch mode := getenv("INVESTIGATOR"); mode {
	case "", investigatorCLI, investigatorAPI:
		cfg.Investigator = mode
	default:
		errs = append(errs, &VarError{Name: "INVESTIGATOR", Reason: reasonInvestigator})
	}

	switch model := getenv("MODEL"); {
	case model == "":
		cfg.Model = defaultModel
	case modelPattern.MatchString(model):
		cfg.Model = model
	default:
		errs = append(errs, &VarError{Name: "MODEL", Reason: reasonModel})
	}

	if n, err := parseWhole(getenv("INVESTIGATION_CONCURRENCY"), "INVESTIGATION_CONCURRENCY",
		defaultInvestigationConcurrency, minInvestigationConcurrency, maxInvestigationConcurrency,
		reasonConcurrency); err != nil {
		errs = append(errs, err)
	} else {
		cfg.InvestigationConcurrency = int(n)
	}
	if n, err := parseWhole(getenv("INVESTIGATION_MAX_TOKENS"), "INVESTIGATION_MAX_TOKENS",
		defaultInvestigationMaxTokens, minInvestigationMaxTokens, maxInvestigationMaxTokens,
		reasonMaxTokens); err != nil {
		errs = append(errs, err)
	} else {
		cfg.InvestigationMaxTokens = n
	}
	if n, err := parseWhole(getenv("INVESTIGATION_MAX_TURNS"), "INVESTIGATION_MAX_TURNS",
		defaultInvestigationMaxTurns, minInvestigationMaxTurns, maxInvestigationMaxTurns,
		reasonMaxTurns); err != nil {
		errs = append(errs, err)
	} else {
		cfg.InvestigationMaxTurns = int(n)
	}
	if n, err := parseWhole(getenv("INVESTIGATION_MAX_MINUTES"), "INVESTIGATION_MAX_MINUTES",
		defaultInvestigationMaxMinutes, minInvestigationMaxMinutes, maxInvestigationMaxMinutes,
		reasonMaxMinutes); err != nil {
		errs = append(errs, err)
	} else {
		cfg.InvestigationMaxMinutes = int(n)
	}
	return errs
}

// parseWhole returns raw, or def when it is empty, as a whole number from lo
// to hi. raw must be canonical decimal: ASCII digits with no sign, space,
// leading zero, fraction or exponent, so its value is what it reads. A refusal
// carries reason, which never quotes raw.
func parseWhole(raw, name string, def, lo, hi int64, reason string) (int64, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	// ParseInt accepts a sign and leading zeros; formatting the number back
	// refuses both, since only the canonical form equals raw.
	if err != nil || strconv.FormatInt(n, 10) != raw || n < lo || n > hi {
		return 0, &VarError{Name: name, Reason: reason}
	}
	return n, nil
}

// logInvestigator is the investigator as LogAttrs writes it: the mode, or
// "off" when there is none.
func (c Config) logInvestigator() string {
	if c.Investigator == "" {
		return "off"
	}
	return c.Investigator
}
