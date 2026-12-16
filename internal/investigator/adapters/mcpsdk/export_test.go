package mcpsdk

// NewHandlerWithMiddleware is newHandler for the tests: it adds the given
// receiving middleware inside the panic recovery, so a test can see what the
// SDK got.
var NewHandlerWithMiddleware = newHandler

// Protect is protect for the tests: it puts the HTTP layer in front of a
// handler that is not the SDK's.
var Protect = protect
