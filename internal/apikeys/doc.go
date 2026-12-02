// Package apikeys holds the API keys of ADR 0002 §13 as settled by ADR
// 0014 decisions 4, 5 and 8: a second credential for the public /mcp
// endpoint, with the docs:read scope only. It creates, lists, revokes and
// checks keys, stamps their last use, and holds the port to the
// repository that keeps them.
//
// A key is KeyPrefix + auth.NewToken() (46 characters). Only the SHA-256
// of the full key (auth.HashToken) and its first 7 characters are stored;
// the key itself is returned once, by Create, and never logged.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/auth and
// internal/platform/{clock,store}. SQLite and HTTP live in
// internal/apikeys/adapters.
package apikeys
