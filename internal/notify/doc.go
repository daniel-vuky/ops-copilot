// Package notify is the notification domain of ADR 0017: the message and
// send types, the Notifier port, the link sanitiser and the link_path and
// address rules.
//
// It is pure Go. It never imports net/smtp, net/http or crypto/tls
// (decision 1, enforced by internal/archtest): the domain builds every
// message as bytes, and the adapters under internal/notify/adapters only
// carry them.
//
// Sanitize (decision 14) is applied to every field of a message before it
// is built for either channel. It puts the field in NFKC, deletes format
// and default-ignorable characters, cuts the field to its bound, turns
// controls into spaces, then replaces every token that holds a link with
// [link removed], unless the token is PUBLIC_URL itself or PUBLIC_URL plus
// a valid link path. It fails closed with ErrSanitize, whose text is fixed
// and never quotes the input.
package notify
