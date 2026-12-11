// Package smtp is the email Notifier of ADR 0017: it carries a message the
// notify domain built (RFC 5322 bytes) to one SMTP server.
//
// Every session is encrypted: SMTP_TLS "starttls" requires the server to
// offer STARTTLS and "tls" opens TLS on connect; TLS is at least 1.2 and
// the certificate is always verified for SMTP_HOST (decision 3). With
// credentials, it authenticates only after TLS is up, with AUTH PLAIN when
// offered, else AUTH LOGIN, so the credentials go on the wire only
// base64-encoded inside TLS. The body is written only through the writer
// of (*smtp.Client).Data, which dot-stuffs it.
//
// One transaction carries one message with one RCPT per recipient
// (decision 6). The dial has a 10 s limit and the whole session one
// deadline, the earlier of the context's and 60 s; cancelling the context
// closes the connection. At most 1 MiB is read from the server in one
// session, and the reply to QUIT after an accepted message is awaited at
// most 5 s. Error texts are fixed phrases plus the reply code
// and enhanced status code (decision 7): never the reply text, a
// recipient or a credential.
package smtp
