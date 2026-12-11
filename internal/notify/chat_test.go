package notify_test

import (
	"encoding/json"
	"errors"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

type chatJSON struct {
	FallbackText string `json:"fallbackText"`
	CardsV2      []struct {
		CardID string `json:"cardId"`
		Card   struct {
			Header struct {
				Title    string  `json:"title"`
				Subtitle *string `json:"subtitle"`
			} `json:"header"`
			Sections []struct {
				Widgets []struct {
					TextParagraph *struct {
						Text string `json:"text"`
					} `json:"textParagraph"`
					ButtonList *struct {
						Buttons []struct {
							Text    string `json:"text"`
							OnClick struct {
								OpenLink struct {
									URL string `json:"url"`
								} `json:"openLink"`
							} `json:"onClick"`
						} `json:"buttons"`
					} `json:"buttonList"`
				} `json:"widgets"`
			} `json:"sections"`
		} `json:"card"`
	} `json:"cardsV2"`
}

type chatView struct {
	fallback, title string
	subtitle        *string
	paragraphs      []string
	buttons         [][2]string // text, url
}

func buildChat(t *testing.T, m notify.Message) (raw []byte, v chatView) {
	t.Helper()
	raw, err := notify.BuildChat(m)
	if err != nil {
		t.Fatalf("BuildChat: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if _, ok := top["text"]; ok {
		t.Errorf("Chat body has a text key: %s", raw)
	}
	var c chatJSON
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	if len(c.CardsV2) != 1 {
		t.Fatalf("%d cards, want 1: %s", len(c.CardsV2), raw)
	}
	card := c.CardsV2[0].Card
	v = chatView{fallback: c.FallbackText, title: card.Header.Title, subtitle: card.Header.Subtitle}
	for _, s := range card.Sections {
		for _, w := range s.Widgets {
			if w.TextParagraph != nil {
				v.paragraphs = append(v.paragraphs, w.TextParagraph.Text)
			}
			if w.ButtonList != nil {
				for _, b := range w.ButtonList.Buttons {
					v.buttons = append(v.buttons, [2]string{b.Text, b.OnClick.OpenLink.URL})
				}
			}
		}
	}
	return raw, v
}

func TestBuildChatCard(t *testing.T) {
	t.Parallel()
	raw, v := buildChat(t, testMessage())
	if v.fallback != "New CVE in openssl" || v.title != "New CVE in openssl" {
		t.Errorf("fallbackText, title = %q, %q", v.fallback, v.title)
	}
	if v.subtitle == nil || *v.subtitle != "high · Payments" {
		t.Errorf("subtitle = %v, want high · Payments", v.subtitle)
	}
	if want := []string{"Two packages are affected.\nUpgrade soon."}; len(v.paragraphs) != 1 || v.paragraphs[0] != want[0] {
		t.Errorf("paragraphs = %q, want %q", v.paragraphs, want)
	}
	if len(v.buttons) != 1 || v.buttons[0] != [2]string{"Open in Ops Copilot", "https://ops.example.com/cves/3"} {
		t.Errorf("buttons = %q, want one Open in Ops Copilot to the link", v.buttons)
	}
	if strings.HasSuffix(string(raw), "\n") {
		t.Errorf("Chat body ends in a newline")
	}
}

func TestBuildChatSubtitle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, severity, project string
		want                    *string
	}{
		{"both", "high", "Payments", ptr("high · Payments")},
		{"severity only", "critical", "", ptr("critical")},
		{"project only", "", "Payments", ptr("Payments")},
		{"neither", "", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := testMessage()
			m.Severity, m.Project = tt.severity, tt.project
			_, v := buildChat(t, m)
			switch {
			case tt.want == nil && v.subtitle != nil:
				t.Errorf("subtitle = %q, want none", *v.subtitle)
			case tt.want != nil && (v.subtitle == nil || *v.subtitle != *tt.want):
				t.Errorf("subtitle = %v, want %q", v.subtitle, *tt.want)
			}
		})
	}
}

func ptr(s string) *string { return &s }

func TestBuildChatNoLinkNoButton(t *testing.T) {
	t.Parallel()
	m := testMessage()
	m.Link = ""
	_, v := buildChat(t, m)
	if len(v.buttons) != 0 {
		t.Errorf("buttons = %q, want none", v.buttons)
	}
	if len(v.paragraphs) != 1 {
		t.Errorf("paragraphs = %q, want the summary", v.paragraphs)
	}
}

// entity matches the escapes html.EscapeString writes.
var entity = regexp.MustCompile(`&(lt|gt|amp|#39|#34);`)

func TestBuildChatEscapesHTML(t *testing.T) {
	t.Parallel()
	m := notify.Message{
		Title:    `<b>bold</b> & <https://x|y> "q" 'a'`,
		Severity: "<i>high</i>",
		Project:  "R&D <team>",
		Summary:  "<a href=x>click</a> & <https://x|y>\nnext",
		Link:     "https://ops.example.com/cves/3",
	}
	raw, v := buildChat(t, m)
	if strings.Contains(string(raw), "<") {
		t.Errorf("Chat JSON holds a raw <: %s", raw)
	}
	wantTitle := html.EscapeString(m.Title)
	if !strings.HasPrefix(wantTitle, "&lt;b&gt;") {
		t.Fatalf("html.EscapeString gave %q", wantTitle)
	}
	if v.fallback != wantTitle || v.title != wantTitle {
		t.Errorf("fallbackText, title = %q, %q, want %q", v.fallback, v.title, wantTitle)
	}
	wantSub := html.EscapeString(m.Severity) + " · " + html.EscapeString(m.Project)
	if v.subtitle == nil || *v.subtitle != wantSub {
		t.Errorf("subtitle = %v, want %q", v.subtitle, wantSub)
	}
	if len(v.paragraphs) != 1 || v.paragraphs[0] != html.EscapeString(m.Summary) {
		t.Errorf("paragraphs = %q, want %q", v.paragraphs, html.EscapeString(m.Summary))
	}
	fields := append([]string{v.fallback, v.title, *v.subtitle, v.buttons[0][0]}, v.paragraphs...)
	for _, f := range fields {
		if strings.ContainsAny(f, "<>") || strings.Contains(entity.ReplaceAllString(f, ""), "&") {
			t.Errorf("text field %q holds a raw <, > or &", f)
		}
	}
}

func TestBuildChatEmptySummary(t *testing.T) {
	t.Parallel()
	_, v := buildChat(t, notify.Message{Title: "t", Link: "https://ops.example.com/settings"})
	if len(v.paragraphs) != 0 {
		t.Errorf("paragraphs = %q, want none for an empty summary", v.paragraphs)
	}
	if len(v.buttons) != 1 {
		t.Errorf("buttons = %q, want the link button", v.buttons)
	}
	_, v = buildChat(t, notify.Message{Title: "t"})
	if v.title != "t" || len(v.paragraphs) != 0 || len(v.buttons) != 0 {
		t.Errorf("card = %+v, want only the header", v)
	}
}

func TestBuildChatTooLarge(t *testing.T) {
	t.Parallel()
	m := testMessage()
	m.Summary = strings.Repeat("&", notify.MaxChatBody/5+1) // each & becomes &amp;
	got, err := notify.BuildChat(m)
	if !errors.Is(err, notify.ErrChatTooLarge) {
		t.Fatalf("BuildChat error = %v, want ErrChatTooLarge", err)
	}
	if got != nil {
		t.Errorf("BuildChat returned %d bytes with its error", len(got))
	}

	// A message just under the bound builds.
	m.Summary = strings.Repeat("y", notify.MaxChatBody-1000)
	raw, err := notify.BuildChat(m)
	if err != nil || len(raw) > notify.MaxChatBody {
		t.Errorf("BuildChat = %d bytes, %v; want it built within the bound", len(raw), err)
	}
}

// The largest message Prepare can return fits a Chat body: the bound only
// fails a message the sanitiser could not produce.
func TestBuildChatFitsPreparedWorstCase(t *testing.T) {
	t.Parallel()
	m, err := notify.Prepare(notify.Notification{
		Kind:     notify.KindCVE,
		Title:    strings.Repeat("&", 300),
		Severity: "critical",
		Project:  strings.Repeat("&", 500),
		Summary:  strings.Repeat("&", 5000),
		LinkPath: "/" + strings.Repeat("a", notify.MaxLinkPathBytes-1),
	}, origin)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := notify.BuildChat(m); err != nil {
		t.Errorf("BuildChat of the worst prepared message: %v", err)
	}
}
