package mcpsdk

// NewHandlerWithMiddleware is newHandler for the tests: it adds the given
// receiving middleware inside the panic recovery, so a test can see what a
// tool sees.
var NewHandlerWithMiddleware = newHandler
