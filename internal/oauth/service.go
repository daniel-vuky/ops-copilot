package oauth

import (
	"log/slog"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// ScopeDocsRead is the only scope the server grants (ADR 0002 §8, ADR
// 0011 §5 and §9).
const ScopeDocsRead = "docs:read"

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo Repository
	// Tx runs the write transactions the Repository writes in (ADR 0005
	// §2).
	Tx store.Transactor
	// Clock gives every stored time; nil means clock.System.
	Clock clock.Clock
	// Allowlist admits the person behind a code or a token (ADR 0007 §1,
	// ADR 0011 §7, §11 and §12).
	Allowlist auth.Allowlist
	// PublicURL is the issuer, an https origin with no trailing slash, as
	// config normalises it (ADR 0011 §18).
	PublicURL string
	// Logger receives failures that the caller only sees as a fixed error
	// (ADR 0011 §17); nil means slog.Default().
	Logger *slog.Logger
}

// Service is the embedded OAuth server's domain (ADR 0002 §8–11, ADR
// 0011): client registration and the cleanup job, and the authorization,
// consent and token rules built on them.
type Service struct {
	repo      Repository
	tx        store.Transactor
	clock     clock.Clock
	allowlist auth.Allowlist
	publicURL string
	log       *slog.Logger
	// lastUsed throttles the last-used stamps of connections to one a
	// minute each (ADR 0014 decision 5).
	lastUsed *store.LastUsed

	// requests are the pending authorization requests (ADR 0011 §4). The
	// zero value is ready, so NewService does not build it.
	requests requestStore
	// grace holds the refresh grace pairs (ADR 0011 §12). The zero value
	// is ready, so NewService does not build it.
	grace graceStore
}

// NewService returns a Service on d.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		repo:      d.Repo,
		tx:        d.Tx,
		clock:     d.Clock,
		allowlist: d.Allowlist,
		publicURL: d.PublicURL,
		log:       d.Logger,
		lastUsed:  store.NewLastUsed(d.Clock, touchEvery),
	}
}

// Resource returns PUBLIC_URL + "/mcp", the only resource a token may be
// for (ADR 0002 §8, ADR 0011 §5 and §15).
func (s *Service) Resource() string {
	return s.publicURL + "/mcp"
}
