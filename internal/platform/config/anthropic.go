package config

import (
	"regexp"
	"strings"
)

// anthropicKeyPattern is the ANTHROPIC_API_KEY of ADR 0033 decision 3.
// Without the m flag, $ matches at the end of the text only, so a trailing
// newline is refused.
var anthropicKeyPattern = regexp.MustCompile(`^sk-ant-[A-Za-z0-9_-]{20,500}$`)

// The keys of that form that are no API key: a token of a person's
// subscription, and a key that manages an organisation.
const (
	anthropicSubscriptionPrefix = "sk-ant-oat"
	anthropicAdminPrefix        = "sk-ant-admin"
)

// Fixed error reasons for ANTHROPIC_API_KEY. Like the others, they never
// contain the raw value.
const (
	reasonAnthropicKeyNeed = "is required when INVESTIGATOR is api"
	reasonAnthropicKey     = "must start with sk-ant- and go on with 20 to 500 ASCII letters, digits, " +
		"underscores or hyphens; a subscription token (sk-ant-oat) or an admin key (sk-ant-admin) is not accepted"
)

// parseAnthropic reads ANTHROPIC_API_KEY (ADR 0033 decision 3) into cfg and
// returns its error. The api investigator requires it; in every other mode it
// is checked when set, and not used. Call it after parseInvestigation, whose
// mode it reads: a refused INVESTIGATOR left none, so no key is asked for.
func parseAnthropic(getenv func(string) string, cfg *Config) []error {
	const name = "ANTHROPIC_API_KEY"
	key := getenv(name)
	switch {
	case key == "":
		if cfg.Investigator == investigatorAPI {
			return []error{&VarError{Name: name, Reason: reasonAnthropicKeyNeed}}
		}
	case !anthropicKeyPattern.MatchString(key),
		strings.HasPrefix(key, anthropicSubscriptionPrefix),
		strings.HasPrefix(key, anthropicAdminPrefix):
		return []error{&VarError{Name: name, Reason: reasonAnthropicKey}}
	default:
		cfg.AnthropicAPIKey = NewSecret(key)
	}
	return nil
}
