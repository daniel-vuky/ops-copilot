package config

// Defaults and bounds of the retention variables, in days (ADR 0032 §3). An
// investigation is kept for at least 2 days, because an event may attach up
// to 24 h after its investigation opened.
const (
	defaultInvestigationRetentionDays  = 90
	minInvestigationRetentionDays      = 2
	defaultWebhookPayloadRetentionDays = 30
	minWebhookPayloadRetentionDays     = 1
	defaultTokenRetentionDays          = 30
	minTokenRetentionDays              = 1
	maxRetentionDays                   = 3650
)

// Fixed error reasons for the retention variables. Like the others, they
// never contain the raw value.
const (
	reasonDaysFrom2 = "must be a whole number of days from 2 to 3650 with no leading zero"
	reasonDaysFrom1 = "must be a whole number of days from 1 to 3650 with no leading zero"
)

// parseRetention reads the retention variables of ADR 0032 §3 into cfg and
// returns their errors in the order INVESTIGATION_RETENTION_DAYS,
// WEBHOOK_PAYLOAD_RETENTION_DAYS, TOKEN_RETENTION_DAYS. Each unset variable
// takes its default.
func parseRetention(getenv func(string) string, cfg *Config) []error {
	var errs []error

	if n, err := parseWhole(getenv("INVESTIGATION_RETENTION_DAYS"), "INVESTIGATION_RETENTION_DAYS",
		defaultInvestigationRetentionDays, minInvestigationRetentionDays, maxRetentionDays,
		reasonDaysFrom2); err != nil {
		errs = append(errs, err)
	} else {
		cfg.InvestigationRetentionDays = int(n)
	}
	if n, err := parseWhole(getenv("WEBHOOK_PAYLOAD_RETENTION_DAYS"), "WEBHOOK_PAYLOAD_RETENTION_DAYS",
		defaultWebhookPayloadRetentionDays, minWebhookPayloadRetentionDays, maxRetentionDays,
		reasonDaysFrom1); err != nil {
		errs = append(errs, err)
	} else {
		cfg.WebhookPayloadRetentionDays = int(n)
	}
	if n, err := parseWhole(getenv("TOKEN_RETENTION_DAYS"), "TOKEN_RETENTION_DAYS",
		defaultTokenRetentionDays, minTokenRetentionDays, maxRetentionDays,
		reasonDaysFrom1); err != nil {
		errs = append(errs, err)
	} else {
		cfg.TokenRetentionDays = int(n)
	}
	return errs
}
