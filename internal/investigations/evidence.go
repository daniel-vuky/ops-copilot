package investigations

import (
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Bounds and fixed texts of a stored step (ADR 0024 §12.3, ADR 0021 §2 and
// §3).
const (
	// argumentsMaxChars is the stored length of a step's arguments, in
	// characters (runes).
	argumentsMaxChars = 8_000
	// answerMaxChars is the stored length of a step's answer, in
	// characters, the note of a cut not counted.
	answerMaxChars = 32_000
	// answerCutNote is the last line of an answer that was cut, as ADR
	// 0021 §2 writes it: a copy of textCut in internal/investigator's
	// toolset.go, which is unexported; TestEvidenceStepMatchesToolset
	// compares the two through a real Toolset.Call.
	answerCutNote = "\n[The result was cut at 32,000 characters.]"
	// answerDropped is the answer of a step whose answer failed the
	// filter, the text of the dropped outcome of ADR 0021 §3: a copy of
	// textDropped in internal/investigator's toolset.go, compared by the
	// same test.
	answerDropped = "The result was dropped because it could not be checked for secrets"
)

// EvidenceStep turns a finished call into the step a run stores (ADR 0024
// §12.3, §13). The arguments, already filtered by Toolset.Call (ADR 0021
// §3), are cleaned by CleanText and cut to 8,000 characters. The answer is
// cleaned, filtered again by secretfilter.Text with no exemption, so stored
// evidence keeps no tool-output exemption (ADR 0012 §10), then cut to
// 32,000 characters with the note of ADR 0021 §2 when cut, here or already
// by Toolset.Call (its note is set aside first). When that filter
// fails, the step is kept with the outcome dropped and the fixed text of
// ADR 0021 §3; otherwise the outcome is the call's. at, the clock time at
// which the recorder received the finished call, stamps the step (ADR 0026
// §1).
func EvidenceStep(s investigator.Step, at time.Time) StoredStep {
	args, _ := secretfilter.Cut(CleanText(s.Arguments), argumentsMaxChars)
	step := StoredStep{
		Tool:      CleanText(s.Tool),
		Arguments: args,
		Outcome:   string(s.Answer.Outcome),
		Duration:  s.Duration,
		At:        at,
	}
	// An answer Toolset.Call already cut ends with the note: it is set
	// aside so the re-filter and the cut never leave a piece of it.
	text, hadNote := strings.CutSuffix(CleanText(s.Answer.Text), answerCutNote)
	answer, err := secretfilter.Text(text, secretfilter.Options{})
	if err != nil {
		step.Outcome = string(investigator.OutcomeDropped)
		step.Answer = answerDropped
		return step
	}
	answer, cut := secretfilter.Cut(answer, answerMaxChars)
	if cut || hadNote {
		answer += answerCutNote
	}
	step.Answer = answer
	return step
}
