// Package overview puts together what the shell and the dashboard show of
// the other domains (ADR 0031): Status, for the Sidebar and the Topbar of
// every page, and Dashboard.
//
// It owns no table and no rule. Each figure comes from the domain that owns
// it, through a port that names that domain's types, so the dashboard
// cannot disagree with the screen it links to. It imports those domains and
// never an adapter; no domain imports it (ADR 0031 decision 1), and
// internal/archtest checks both. It does not import
// internal/platform/config either: the settings it shows are plain values
// of Settings (ADR 0019 decision 1).
//
// The view types have no field for a webhook's path hint or last 4, a
// channel's target or an error text, so none can reach an answer (ADR 0031
// decision 1).
package overview
