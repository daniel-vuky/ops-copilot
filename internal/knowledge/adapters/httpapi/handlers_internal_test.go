package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// toJSON sends the upload time in UTC whatever the zone of the Document.
func TestToJSONUploadedAtIsUTC(t *testing.T) {
	t.Parallel()
	zone := time.FixedZone("UTC+7", 7*60*60)
	d := knowledge.Document{
		ID:         1,
		Name:       "a.md",
		Type:       knowledge.TypeMarkdown,
		State:      knowledge.StateExtracting,
		UploadedAt: time.Date(2026, 11, 30, 16, 0, 0, 0, zone),
	}
	body, err := json.Marshal(toJSON(d))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if want := `"uploaded_at":"2026-11-30T09:00:00Z"`; !strings.Contains(string(body), want) {
		t.Errorf("JSON %s, want it to hold %s", body, want)
	}
}
