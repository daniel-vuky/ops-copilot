// Package anthropicapi is the api adapter of the investigations.Investigator
// port: it plays an attempt with the Anthropic Messages API (ADR 0033). It is
// the only package that imports the Anthropic SDK (decision 1), and it uses
// the SDK's Messages service, types and options only, and no beta.
//
// One request is one call of client.ask (client.go): the SDK sends it, tries
// it again before the stream begins, and gives the events of the answer, which
// readAnswer (answer.go) turns into an answer. Nothing of the client comes from
// the environment but the proxy of the default transport (decision 2).
//
// Whatever goes wrong becomes a *failure of fixed text (failure.go), which
// wraps no error of the SDK or of net/http: those hold the API's message, and
// can hold the key (decision 9).
package anthropicapi
