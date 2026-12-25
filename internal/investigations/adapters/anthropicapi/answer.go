package anthropicapi

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/ssestream"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// answer is one complete answer of the model.
type answer struct {
	message   anthropic.MessageParam // the answer as it goes back in the next request
	calls     []toolCall             // in the order of the answer
	text      string                 // its texts that are not empty, joined by "\n"
	hasText   bool
	stop      anthropic.StopReason
	category  string // of a refusal, reduced by knownCategory; "" for another stop
	usage     investigations.Usage
	requestID string // valid, or ""
}

// toolCall is a call the model asks for.
type toolCall struct {
	id, name string
	// input is the input as it was streamed, "{}" when none was. It is not
	// checked: it may be no object, or no JSON at all.
	input json.RawMessage
}

// errIncomplete says that a stream ended well but without a whole answer.
var errIncomplete = errors.New("anthropicapi: the stream ended without message_stop")

// errOutOfPlace says that a message_start came after the first event.
var errOutOfPlace = errors.New("anthropicapi: the stream started a message twice or too late")

// readAnswer reads stream up to message_stop, which makes the answer complete
// (ADR 0033 decision 8). onText gets the whole text so far each time it grows.
// The error is errIncomplete, errOutOfPlace or one of the SDK, which must not
// be shown.
func readAnswer(stream *ssestream.Stream[anthropic.MessageStreamEventUnion], onText func(text string)) (answer, error) {
	r := answerReader{inputs: map[int64][]byte{}, onText: onText}
	for stream.Next() {
		event := stream.Current()
		if err := r.add(event); err != nil {
			return answer{}, err
		}
		// Without a message_start there is no message to complete.
		if event.Type == "message_stop" && r.started {
			return r.answer(), nil
		}
	}
	if err := stream.Err(); err != nil {
		return answer{}, err
	}
	return answer{}, errIncomplete
}

// answerReader puts the events of one stream together.
type answerReader struct {
	message anthropic.Message
	started bool // a message_start was seen
	// inputs holds the input of each block as it was streamed. Accumulate
	// replaces one that is not valid JSON by {}, so the message cannot tell.
	inputs map[int64][]byte
	// text is the texts so far, in the order of their blocks; textBlock is the
	// last block that gave it any.
	text      strings.Builder
	textBlock int64
	onText    func(text string)
}

// add takes one event. It refuses one that is out of place.
func (r *answerReader) add(event anthropic.MessageStreamEventUnion) error {
	if event.Type == "message_start" {
		// Accumulate would drop the blocks so far, but their text was given out.
		if r.started || len(r.message.Content) > 0 {
			return errOutOfPlace
		}
		r.started = true
	}
	if err := r.message.Accumulate(event); err != nil {
		return err
	}
	switch event.Type {
	case "content_block_start":
		if event.ContentBlock.Type == "text" {
			r.addText(event.Index, event.ContentBlock.Text)
		}
	case "content_block_delta":
		// A delta that does not fit its block is neither text nor input.
		// Accumulate has checked the index.
		block := r.message.Content[event.Index].Type
		switch {
		case event.Delta.Type == "text_delta" && block == "text":
			r.addText(event.Index, event.Delta.Text)
		case event.Delta.Type == "input_json_delta" && block == "tool_use":
			r.inputs[event.Index] = append(r.inputs[event.Index], event.Delta.PartialJSON...)
		}
	}
	return nil
}

// addText adds a piece of the text of a block, which the message holds already.
// An empty one changes nothing, so a block without text leaves no line break.
func (r *answerReader) addText(block int64, piece string) {
	if piece == "" {
		return
	}
	if block < r.textBlock {
		// A block before the last one grew, which the API does not do today.
		r.rebuildText()
	} else {
		if r.text.Len() > 0 && block > r.textBlock {
			r.text.WriteString("\n")
		}
		r.textBlock = block
		r.text.WriteString(piece)
	}
	r.onText(r.text.String())
}

// rebuildText puts the text together again from the blocks of the message.
func (r *answerReader) rebuildText() {
	r.text.Reset()
	for _, block := range r.message.Content {
		if block.Type != "text" || block.Text == "" {
			continue
		}
		if r.text.Len() > 0 {
			r.text.WriteString("\n")
		}
		r.text.WriteString(block.Text)
	}
}

// answer returns the complete answer, without its request id.
func (r *answerReader) answer() answer {
	m := &r.message
	a := answer{
		message: m.ToParam(),
		text:    r.text.String(),
		hasText: r.text.Len() > 0,
		stop:    m.StopReason,
		usage: investigations.Usage{
			Input:         m.Usage.InputTokens,
			CacheCreation: m.Usage.CacheCreationInputTokens,
			CacheRead:     m.Usage.CacheReadInputTokens,
			Output:        m.Usage.OutputTokens,
		},
	}
	if m.StopReason == anthropic.StopReasonRefusal {
		a.category = knownCategory(m.StopDetails.Category)
	}
	for i, block := range m.Content {
		if block.Type != "tool_use" {
			continue
		}
		if len(block.Input) == 0 {
			// The start event had none either. It would go back as null, which
			// the API does not accept.
			block.Input = json.RawMessage("{}")
			if back := a.message.OfAssistant.Content[i].OfToolUse; back != nil {
				back.Input = block.Input
			}
		}
		input := json.RawMessage(r.inputs[int64(i)])
		if len(input) == 0 {
			input = block.Input // as the start event gave it
		}
		a.calls = append(a.calls, toolCall{id: block.ID, name: block.Name, input: input})
	}
	return a
}
