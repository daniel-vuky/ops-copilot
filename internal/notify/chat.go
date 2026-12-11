package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"html"
)

// MaxChatBody is Google Chat's limit on a message body, in bytes (ADR 0017
// decision 16).
const MaxChatBody = 32000

// ErrChatTooLarge is returned by BuildChat for a body over MaxChatBody.
var ErrChatTooLarge = errors.New("notify: chat message over 32,000 bytes")

// errChatEncode is returned when the card cannot be encoded, which a card
// of strings never causes; its text is fixed.
var errChatEncode = errors.New("notify: chat message encoding failed")

// Chat card rendering of ADR 0017 decision 16.
const (
	chatCardID     = "notification"
	chatButtonText = "Open in Ops Copilot"
)

type chatMessage struct {
	FallbackText string      `json:"fallbackText"`
	CardsV2      []chatEntry `json:"cardsV2"`
}

type chatEntry struct {
	CardID string   `json:"cardId"`
	Card   chatCard `json:"card"`
}

type chatCard struct {
	Header   chatHeader    `json:"header"`
	Sections []chatSection `json:"sections,omitempty"`
}

type chatHeader struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

type chatSection struct {
	Widgets []chatWidget `json:"widgets"`
}

type chatWidget struct {
	TextParagraph *chatText       `json:"textParagraph,omitempty"`
	ButtonList    *chatButtonList `json:"buttonList,omitempty"`
}

type chatText struct {
	Text string `json:"text"`
}

type chatButtonList struct {
	Buttons []chatButton `json:"buttons"`
}

type chatButton struct {
	Text    string      `json:"text"`
	OnClick chatOnClick `json:"onClick"`
}

type chatOnClick struct {
	OpenLink chatOpenLink `json:"openLink"`
}

type chatOpenLink struct {
	URL string `json:"url"`
}

// BuildChat returns the Google Chat JSON body of m (ADR 0017 decision 16):
// one cardsV2 card with fallbackText the title and no text key; the header
// title is the title and the subtitle "severity · project" (only the parts
// that are set, none when neither is); one text paragraph with the summary
// when there is one; and one "Open in Ops Copilot" button whose openLink
// URL is m.Link when there is a link.
//
// Every text field is HTML-escaped, so neither Chat's HTML subset nor its
// <url|text> link syntax can be injected; the link is only JSON-encoded.
// The JSON is encoded without HTML escaping, so the body holds no "<". A
// body over MaxChatBody returns ErrChatTooLarge and no bytes.
func BuildChat(m Message) ([]byte, error) {
	title := html.EscapeString(m.Title)
	subtitle := html.EscapeString(m.Severity)
	if m.Project != "" {
		if subtitle != "" {
			subtitle += " · "
		}
		subtitle += html.EscapeString(m.Project)
	}
	var widgets []chatWidget
	if m.Summary != "" {
		widgets = append(widgets, chatWidget{TextParagraph: &chatText{Text: html.EscapeString(m.Summary)}})
	}
	if m.Link != "" {
		widgets = append(widgets, chatWidget{ButtonList: &chatButtonList{Buttons: []chatButton{{
			Text:    chatButtonText,
			OnClick: chatOnClick{OpenLink: chatOpenLink{URL: m.Link}},
		}}}})
	}
	card := chatCard{Header: chatHeader{Title: title, Subtitle: subtitle}}
	if len(widgets) > 0 {
		card.Sections = []chatSection{{Widgets: widgets}}
	}
	msg := chatMessage{
		FallbackText: title,
		CardsV2:      []chatEntry{{CardID: chatCardID, Card: card}},
	}

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(msg); err != nil {
		return nil, errChatEncode
	}
	body := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	if len(body) > MaxChatBody {
		return nil, ErrChatTooLarge
	}
	return body, nil
}
