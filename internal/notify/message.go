package notify

// Message is a notification ready to build for a channel: every text field
// has passed Sanitize, and Link is PUBLIC_URL plus the notification's link
// path, or "" when it has none (ADR 0017 decisions 14 and 16).
type Message struct {
	Title    string
	Severity string
	Project  string
	Summary  string
	Link     string
}

// Prepare sanitises every field of n for publicURL and adds the link after
// sanitising, so the sanitiser never sees it (ADR 0017 decisions 14 and
// 16). Title, severity and project are one-line. Each field is cut to its
// bound inside Sanitize, before link replacement, and never again after it:
// a cut after replacement could shorten a kept on-origin link into another
// host. A field may therefore end longer than its bound.
//
// A stored link path that fails ValidLinkPath, or any sanitiser failure,
// returns ErrSanitize and the zero Message.
func Prepare(n Notification, publicURL string) (Message, error) {
	var (
		m   Message
		err error
	)
	sanitize := func(dst *string, s string, oneLine bool, maxBytes int) {
		if err == nil {
			*dst, err = Sanitize(s, publicURL, oneLine, maxBytes)
		}
	}
	sanitize(&m.Title, n.Title, true, MaxTitleBytes)
	sanitize(&m.Severity, n.Severity, true, 0)
	sanitize(&m.Project, n.Project, true, MaxProjectBytes)
	sanitize(&m.Summary, n.Summary, false, MaxSummaryBytes)
	if err != nil {
		return Message{}, ErrSanitize
	}
	if n.LinkPath != "" {
		if !ValidLinkPath(n.LinkPath) {
			return Message{}, ErrSanitize
		}
		m.Link = publicURL + n.LinkPath
	}
	return m, nil
}
