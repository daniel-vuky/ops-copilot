package anthropicapi_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/anthropicapi"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// observed is the adapter as the shared test set watches it: what the model
// got is what the bodies of the requests hold.
type observed struct {
	*anthropicapi.Adapter
	api *anthropicapi.FakeAPI
}

// Requests returns what the first request held: the test set calls
// Investigate once for each adapter.
func (o observed) Requests() []investigations.Request {
	bodies := o.api.Bodies()
	if len(bodies) == 0 {
		return nil
	}
	first := bodies[0]
	req := investigations.Request{Model: first.Model}
	if len(first.System) == 1 {
		req.System = first.System[0].Text
	}
	if len(first.Messages) == 1 && len(first.Messages[0].Content) == 1 {
		req.Prompt = first.Messages[0].Content[0].Text
	}
	return []investigations.Request{req}
}

// Received returns the tool results in the last message of each request.
func (o observed) Received() [][]string {
	var out [][]string
	for _, body := range o.api.Bodies() {
		var texts []string
		for _, block := range body.Messages[len(body.Messages)-1].Content {
			if block.Type != "tool_result" {
				continue
			}
			var text strings.Builder
			for _, part := range block.Content {
				text.WriteString(part.Text)
			}
			texts = append(texts, text.String())
		}
		out = append(out, texts)
	}
	return out
}

// Offered returns the tools the last request listed.
func (o observed) Offered() []string {
	bodies := o.api.Bodies()
	if len(bodies) == 0 {
		return nil
	}
	var out []string
	for _, tool := range bodies[len(bodies)-1].Tools {
		out = append(out, tool.Name)
	}
	return out
}

// StopsAtRefusal returns true: the loop is ours.
func (o observed) StopsAtRefusal() bool { return true }

// play returns the replies of a script of the shared test set.
func play(s investigatortest.Script) []anthropicapi.FakeReply {
	var replies []anthropicapi.FakeReply
	for i, turn := range s.Turns {
		if i+1 == s.FailAt {
			text := "failed"
			if s.Fail != nil {
				text = s.Fail.Error()
			}
			if errors.Is(s.Fail, investigations.ErrPermanent) {
				return append(replies, anthropicapi.ErrorReply(401, "authentication_error", text, nil))
			}
			failed := anthropicapi.Event("error", anthropicapi.ErrorBody("api_error", text))
			begun := anthropicapi.FakeAnswer{}.Parts()[:1]
			return append(replies, anthropicapi.FakeReply{Parts: append(begun, failed)})
		}
		answer := anthropicapi.FakeAnswer{Stop: "end_turn", Usage: anthropicapi.FakeUsage(turn.Usage)}
		if turn.Thinking != "" {
			answer.Blocks = append(answer.Blocks, anthropicapi.ThinkingBlock(turn.Thinking, "c2ln"))
		}
		if turn.Text != "" {
			answer.Blocks = append(answer.Blocks, anthropicapi.TextBlock(turn.Text))
		}
		for j, call := range turn.Calls {
			answer.Stop = "tool_use"
			answer.Blocks = append(answer.Blocks,
				anthropicapi.CallBlock(fmt.Sprintf("toolu_%d_%d", i+1, j+1), call.Name, string(call.Args)))
		}
		replies = append(replies, answer.Reply("req_conformance"))
	}
	return replies
}

func TestConformance(t *testing.T) {
	investigatortest.RunConformance(t, func(t *testing.T, _ investigatortest.Harness, s investigatortest.Script) investigations.Investigator {
		api := anthropicapi.NewFakeAPI(t)
		api.Play(play(s)...)
		var log bytes.Buffer
		adapter, err := anthropicapi.New(anthropicapi.Options{
			Key:       config.NewSecret(anthropicapi.TestKey),
			UserAgent: anthropicapi.TestUserAgent,
			Logger:    slog.New(slog.NewTextHandler(&log, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		adapter.UseAPI(api)
		o := observed{Adapter: adapter, api: api}
		t.Cleanup(func() {
			secrets := []string{anthropicapi.TestKey, "sentinel"}
			for _, req := range o.Requests() {
				secrets = append(secrets, req.Prompt)
			}
			for _, secret := range secrets {
				if secret == "" || strings.Contains(log.String(), secret) {
					t.Errorf("the log holds %q: %s", secret, log.String())
				}
			}
			if n := strings.Count(log.String(), "\n"); (n != 0) != (s.FailAt > 0) || n > 1 {
				t.Errorf("%d log lines, want one for a failure only: %s", n, log.String())
			}
		})
		return o
	})
}
