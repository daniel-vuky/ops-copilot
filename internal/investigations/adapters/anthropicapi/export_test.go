package anthropicapi

import "github.com/anthropics/anthropic-sdk-go/v2/option"

// What the shared test set, which only an external test package may import,
// needs of the fake Messages API.
type (
	FakeAPI    = fakeAPI
	FakeReply  = reply
	FakeAnswer = fakeAnswer
	FakeBlock  = fakeBlock
	FakeUsage  = fakeUsage
)

var (
	NewFakeAPI    = newFakeAPI
	TextBlock     = textBlock
	ThinkingBlock = thinkingBlock
	CallBlock     = callBlock
	Event         = event
	ErrorBody     = errorBody
	ErrorReply    = errorReply
)

const (
	TestKey       = testKey
	TestUserAgent = testUserAgent
)

// UseAPI points an adapter that New made at f. Nothing outside this package's
// tests can.
func (a *Adapter) UseAPI(f *FakeAPI) {
	a.client.messages.Options = append(a.client.messages.Options, option.WithBaseURL(f.URL))
}
