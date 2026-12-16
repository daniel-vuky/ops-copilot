package config

import (
	"regexp"
	"strconv"
	"strings"
)

// New Relic regions of ADR 0022 decision 8.
const (
	newRelicRegionUS = "us"
	newRelicRegionEU = "eu"
	newRelicRegionJP = "jp"
)

// maxNewRelicAccountID is the largest account id: NerdGraph takes it as a
// GraphQL Int, which is a signed 32-bit number.
const maxNewRelicAccountID = 1<<31 - 1

// newRelicKeyPattern is a New Relic user key, in the form the secret filter
// masks as newrelic_key (ADR 0022 decision 8). Without the m flag, $ matches
// at the end of the text only, so a trailing newline is refused.
var newRelicKeyPattern = regexp.MustCompile(`^NRAK-[A-Za-z0-9]{20,}$`)

// Fixed error reasons for the New Relic variables. Like the others, they
// never contain the raw value.
const (
	reasonNewRelicNeed    = "is required when another NEW_RELIC_ variable is set"
	reasonNewRelicKey     = "must be a New Relic user key: NRAK- and at least 20 ASCII letters or digits"
	reasonNewRelicAccount = "must be a whole number from 1 to 2147483647 with no leading zero"
	reasonNewRelicRegion  = "must be us, eu or jp"
)

// NewRelicConfigured reports whether the New Relic variables are set, so the
// investigator gets the New Relic tools (ADR 0022 decision 8). Load sets the
// key, the account and the region together or not at all.
func (c Config) NewRelicConfigured() bool {
	return c.NewRelicAccountID != 0
}

// parseNewRelic reads the NEW_RELIC_* variables of ADR 0022 decision 8 into
// cfg and returns their errors in the order NEW_RELIC_USER_API_KEY,
// NEW_RELIC_ACCOUNT_ID, NEW_RELIC_REGION. With none of them set, New Relic is
// not configured; with any of them set, both the key and the account are
// required.
func parseNewRelic(getenv func(string) string, cfg *Config) []error {
	key := getenv("NEW_RELIC_USER_API_KEY")
	rawAccount := getenv("NEW_RELIC_ACCOUNT_ID")
	rawRegion := getenv("NEW_RELIC_REGION")

	if key == "" && rawAccount == "" && rawRegion == "" {
		return nil
	}

	var errs []error
	switch {
	case key == "":
		errs = append(errs, &VarError{Name: "NEW_RELIC_USER_API_KEY", Reason: reasonNewRelicNeed})
	case !newRelicKeyPattern.MatchString(key):
		errs = append(errs, &VarError{Name: "NEW_RELIC_USER_API_KEY", Reason: reasonNewRelicKey})
	default:
		cfg.NewRelicUserAPIKey = NewSecret(key)
	}

	switch account, ok := parseNewRelicAccount(rawAccount); {
	case rawAccount == "":
		errs = append(errs, &VarError{Name: "NEW_RELIC_ACCOUNT_ID", Reason: reasonNewRelicNeed})
	case !ok:
		errs = append(errs, &VarError{Name: "NEW_RELIC_ACCOUNT_ID", Reason: reasonNewRelicAccount})
	default:
		cfg.NewRelicAccountID = account
	}

	switch region := strings.ToLower(rawRegion); region {
	case "":
		cfg.NewRelicRegion = newRelicRegionUS
	case newRelicRegionUS, newRelicRegionEU, newRelicRegionJP:
		cfg.NewRelicRegion = region
	default:
		errs = append(errs, &VarError{Name: "NEW_RELIC_REGION", Reason: reasonNewRelicRegion})
	}
	return errs
}

// parseNewRelicAccount returns raw as a number from 1 to
// maxNewRelicAccountID. Only the canonical decimal form is allowed, so a
// sign, a leading zero, a space or a fraction is refused.
func parseNewRelicAccount(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 || n > maxNewRelicAccountID || strconv.FormatInt(n, 10) != raw {
		return 0, false
	}
	return n, true
}
