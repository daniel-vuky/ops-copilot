package main

import (
	"context"
	"errors"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// mcpChecker is the credential checker of the /mcp middleware (ADR 0014
// decision 10): OAuth access tokens go to oauth.Service.CheckAccessToken
// (ADR 0011 §15), API keys to apikeys.Service.Check (ADR 0014 decision 8),
// and each last-use stamp to its own service (decision 5).
type mcpChecker struct {
	oauth *oauth.Service
	keys  *apikeys.Service
}

// CheckAccessToken returns the person behind token and its connection's
// id. oauth.ErrRefused becomes mcpsdk.ErrRefused (401, or 429 past the
// limit); any other error, a store fault, is passed through (500).
func (c mcpChecker) CheckAccessToken(ctx context.Context, token string) (auth.Principal, int64, error) {
	p, id, err := c.oauth.CheckAccessToken(ctx, token)
	return refusal(p, id, err, oauth.ErrRefused)
}

// CheckKey returns the person behind key and the key's id.
// apikeys.ErrRefused becomes mcpsdk.ErrRefused; any other error is passed
// through.
func (c mcpChecker) CheckKey(ctx context.Context, key string) (auth.Principal, int64, error) {
	p, id, err := c.keys.Check(ctx, key)
	return refusal(p, id, err, apikeys.ErrRefused)
}

// TouchConnection stamps the last use of connection id
// (oauth.Service.TouchConnection).
func (c mcpChecker) TouchConnection(ctx context.Context, id int64) {
	c.oauth.TouchConnection(ctx, id)
}

// TouchKey stamps the last use of API key id (apikeys.Service.Touch).
func (c mcpChecker) TouchKey(ctx context.Context, id int64) {
	c.keys.Touch(ctx, id)
}

// refusal returns p and id when err is nil, mcpsdk.ErrRefused when err is
// the domain's refused, and err itself otherwise. A refusal never carries
// a person or an id.
func refusal(p auth.Principal, id int64, err, refused error) (auth.Principal, int64, error) {
	switch {
	case err == nil:
		return p, id, nil
	case errors.Is(err, refused):
		return auth.Principal{}, 0, mcpsdk.ErrRefused
	default:
		return auth.Principal{}, 0, err
	}
}
