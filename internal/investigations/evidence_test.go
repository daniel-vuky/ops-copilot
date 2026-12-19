package investigations_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

func TestEvidenceStep(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	const (
		cutNote     = "\n[The result was cut at 32,000 characters.]"
		droppedText = "The result was dropped because it could not be checked for secrets"
		hex32       = "9f86d081884c7d659a2feaa0c55ad015"
		hex40       = "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"
	)

	t.Run("copies and cleans", func(t *testing.T) {
		t.Parallel()
		got := investigations.EvidenceStep(investigator.Step{
			Tool:      "search_docs",
			Arguments: "{\"query\":\"disk\x00 full \xff\"}",
			Answer:    investigator.Answer{Text: "found\x00 it \xff", Outcome: investigator.OutcomeOK},
			Duration:  1500 * time.Millisecond,
		}, at)
		want := investigations.StoredStep{
			Tool:      "search_docs",
			Arguments: "{\"query\":\"disk\uFFFD full \uFFFD\"}",
			Outcome:   "ok",
			Answer:    "found\uFFFD it \uFFFD",
			Duration:  1500 * time.Millisecond,
			At:        at,
		}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	t.Run("outcome copied", func(t *testing.T) {
		t.Parallel()
		for _, o := range []investigator.Outcome{
			investigator.OutcomeOK, investigator.OutcomeRefused, investigator.OutcomeBusy, investigator.OutcomeCancelled,
			investigator.OutcomeEnded, investigator.OutcomeDropped, investigator.OutcomeFailed,
		} {
			got := investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: "x", Outcome: o}}, at)
			if got.Outcome != string(o) || got.Answer != "x" {
				t.Errorf("outcome %q: got %q with answer %q", o, got.Outcome, got.Answer)
			}
		}
	})

	t.Run("arguments cut, not filtered", func(t *testing.T) {
		t.Parallel()
		args := `{"q":"` + strings.Repeat("é", 9_000) + `"}`
		got := investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: args, Answer: investigator.Answer{Outcome: investigator.OutcomeOK}}, at)
		if n := utf8.RuneCountInString(got.Arguments); n != 8_000 {
			t.Errorf("want 8,000 characters of arguments, got %d", n)
		}
		if !strings.HasPrefix(args, got.Arguments) {
			t.Error("the arguments are not a prefix of the original")
		}

		// Arguments are already filtered by Toolset.Call (ADR 0021 §3);
		// a 40-hex value it let through stays.
		kept := `{"commit":"` + hex40 + `"}`
		got = investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: kept, Answer: investigator.Answer{Outcome: investigator.OutcomeOK}}, at)
		if got.Arguments != kept {
			t.Errorf("arguments changed: %q", got.Arguments)
		}
	})

	t.Run("answer refiltered with no exemption", func(t *testing.T) {
		t.Parallel()
		// What Toolset.Call keeps under ToolOutput with traceId as an
		// identifier: the trace id and the commit.
		answer := `{"traceId":"` + hex32 + `","commit":"` + hex40 + `","token":"` + githubToken() + `"}`
		got := investigations.EvidenceStep(investigator.Step{Tool: "nr", Arguments: "{}", Answer: investigator.Answer{Text: answer, Outcome: investigator.OutcomeOK}}, at)
		want := `{"traceId":"[REDACTED:high_entropy]","commit":"[REDACTED:high_entropy]","token":"[REDACTED:github_token]"}`
		if got.Answer != want {
			t.Errorf("answer = %q, want %q", got.Answer, want)
		}
		if got.Outcome != "ok" {
			t.Errorf("outcome = %q", got.Outcome)
		}
	})

	t.Run("answer cut with the note", func(t *testing.T) {
		t.Parallel()
		long := strings.Repeat("é", 40_000)
		got := investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: long, Outcome: investigator.OutcomeOK}}, at)
		if !strings.HasSuffix(got.Answer, cutNote) {
			t.Fatalf("no cut note: tail %q", got.Answer[max(0, len(got.Answer)-60):])
		}
		if n := utf8.RuneCountInString(strings.TrimSuffix(got.Answer, cutNote)); n != 32_000 {
			t.Errorf("want 32,000 characters before the note, got %d", n)
		}

		// An answer Toolset.Call already cut, whose markers grew past the
		// bound, is cut again with one note.
		pre := strings.Repeat("a ", 15_990) + hex32 + " " + hex32 + cutNote
		got = investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: pre, Outcome: investigator.OutcomeOK}}, at)
		if strings.Count(got.Answer, "[The result was cut") != 1 || !strings.HasSuffix(got.Answer, cutNote) {
			t.Errorf("want exactly one note at the end: tail %q", got.Answer[max(0, len(got.Answer)-120):])
		}
		if strings.Contains(got.Answer, hex32) {
			t.Error("an unexempted hex value stayed")
		}

		// An answer Toolset.Call cut, which the re-filter shrinks, keeps
		// one whole note and no piece of the old one.
		shrunk := strings.Repeat("a ", 15_980) + hex40 // 32,000 characters
		got = investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: shrunk + cutNote, Outcome: investigator.OutcomeOK}}, at)
		if want := strings.Repeat("a ", 15_980) + "[REDACTED:high_entropy]" + cutNote; got.Answer != want {
			t.Errorf("shrunk answer: tail %q, want tail %q", got.Answer[max(0, len(got.Answer)-80):], want[len(want)-80:])
		}

		// An answer at the bound is not cut.
		exact := strings.Repeat("é", 32_000)
		got = investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: exact, Outcome: investigator.OutcomeOK}}, at)
		if got.Answer != exact {
			t.Error("an answer of 32,000 characters was changed")
		}
	})

	t.Run("refilter failure drops the answer", func(t *testing.T) {
		t.Parallel()
		big := strings.Repeat("a", 4<<20+1)
		got := investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: investigator.Answer{Text: big, Outcome: investigator.OutcomeOK}, Duration: time.Second}, at)
		want := investigations.StoredStep{Tool: "t", Arguments: "{}", Outcome: "dropped", Answer: droppedText, Duration: time.Second, At: at}
		if got != want {
			t.Errorf("got %+v, want %+v", short1(got.Answer), want)
		}
	})
}

// TestEvidenceStepMatchesToolset checks that the note and the dropped text
// EvidenceStep writes are those of a real Toolset.Call (ADR 0021 §2, §3),
// whose constants are unexported.
func TestEvidenceStepMatchesToolset(t *testing.T) {
	t.Parallel()

	answering := func(text string) func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
		return func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			return investigator.TextResult(text), nil
		}
	}
	schema := json.RawMessage(`{"type":"object"}`)
	tools, err := investigator.NewToolset(investigator.Options{Logger: slog.New(slog.DiscardHandler)},
		investigator.Tool{Name: "long", InputSchema: schema, Call: answering(strings.Repeat("é", 40_000))},
		investigator.Tool{Name: "huge", InputSchema: schema, Call: answering(strings.Repeat("a", 4<<20+1))},
	)
	if err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	runs := investigator.NewRuns()
	t.Cleanup(runs.CloseAll)
	run := runs.Open(t.Context(), investigator.RunInfo{ID: 1, ProjectID: 1}, nil)
	at := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)

	cut := tools.Call(t.Context(), run, "long", json.RawMessage(`{}`))
	if cut.Outcome != investigator.OutcomeOK || !strings.Contains(cut.Text, "\n[") {
		t.Fatalf("Toolset.Call did not cut: outcome %q", cut.Outcome)
	}
	if got := investigations.EvidenceStep(investigator.Step{Tool: "long", Arguments: "{}", Answer: cut}, at); got.Answer != cut.Text {
		t.Errorf("EvidenceStep changed the cut answer: tail %q, Toolset tail %q",
			got.Answer[max(0, len(got.Answer)-60):], cut.Text[max(0, len(cut.Text)-60):])
	}

	dropped := tools.Call(t.Context(), run, "huge", json.RawMessage(`{}`))
	if dropped.Outcome != investigator.OutcomeDropped {
		t.Fatalf("Toolset.Call did not drop: outcome %q", dropped.Outcome)
	}
	big := investigator.Answer{Text: strings.Repeat("a", 4<<20+1), Outcome: investigator.OutcomeOK}
	if got := investigations.EvidenceStep(investigator.Step{Tool: "t", Arguments: "{}", Answer: big}, at); got.Answer != dropped.Text {
		t.Errorf("dropped text %q, Toolset's %q", got.Answer, dropped.Text)
	}
}
