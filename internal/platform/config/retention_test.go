package config_test

import (
	"strconv"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The retention variables of ADR 0032 §3.
const (
	investigationRetentionVar = "INVESTIGATION_RETENTION_DAYS"
	payloadRetentionVar       = "WEBHOOK_PAYLOAD_RETENTION_DAYS"
	tokenRetentionVar         = "TOKEN_RETENTION_DAYS" //nolint:gosec // G101: a variable name, not a credential
)

// The fixed errors of the retention variables. A refused value is reported
// with exactly one of them, so no error can hold the value.
const (
	investigationRetentionBad = investigationRetentionVar +
		": must be a whole number of days from 2 to 3650 with no leading zero"
	payloadRetentionBad = payloadRetentionVar +
		": must be a whole number of days from 1 to 3650 with no leading zero"
	tokenRetentionBad = tokenRetentionVar +
		": must be a whole number of days from 1 to 3650 with no leading zero"
)

func TestLoadRetention(t *testing.T) {
	t.Parallel()

	vars := []struct {
		name    string
		lo, def int
		bad     string
		refused []string // besides the values every variable refuses
		get     func(config.Config) int
	}{
		{investigationRetentionVar, 2, 90, investigationRetentionBad, []string{"1"},
			func(c config.Config) int { return c.InvestigationRetentionDays }},
		{payloadRetentionVar, 1, 30, payloadRetentionBad, nil,
			func(c config.Config) int { return c.WebhookPayloadRetentionDays }},
		{tokenRetentionVar, 1, 30, tokenRetentionBad, nil,
			func(c config.Config) int { return c.TokenRetentionDays }},
	}
	for _, v := range vars {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			accepted := map[string]int{"": v.def}
			for _, n := range []int{v.lo, v.def, 3650} {
				accepted[strconv.Itoa(n)] = n
			}
			for raw, want := range accepted {
				cfg, err := config.Load(env(withRequired(map[string]string{v.name: raw})))
				if err != nil {
					t.Errorf("%s=%q: unexpected error: %v", v.name, raw, err)
					continue
				}
				if got := v.get(cfg); got != want {
					t.Errorf("%s=%q: got %d, want %d", v.name, raw, got, want)
				}
			}
			for _, raw := range append([]string{
				"0", "-1", "+30", "030", "30 ", "30d", "1.5", "3651",
				"123456789012345678901234567890",
			}, v.refused...) {
				loadRefused(t, map[string]string{v.name: raw}, v.name, v.bad)
			}
		})
	}
}
