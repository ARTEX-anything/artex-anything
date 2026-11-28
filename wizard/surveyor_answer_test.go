package wizard

// surveyor_answer_test.go — the SurveyIO.Answer seam: ask_user backed by a
// caller-owned reply queue (the server's persisted job questions) instead of
// stdin. Hermetic, same scripted-provider pattern as surveyor_test.go.

import (
	"context"
	"io"
	"iter"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// recordingProvider wraps a scripted provider and captures every
// CompletionRequest, so a test can assert what the surveyor actually fed
// back to the model (e.g. that an abstained question surfaced as the
// NOT_AVAILABLE reply, never as an empty tool result).
type recordingProvider struct {
	*scriptedSurveyorProvider

	mu   sync.Mutex
	reqs []llm.CompletionRequest
}

func (p *recordingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	return p.scriptedSurveyorProvider.Complete(ctx, req)
}

func (p *recordingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	return p.scriptedSurveyorProvider.Stream(ctx, req)
}

// toolResultTexts collects every tool_result text block carried in a
// request's messages.
func toolResultTexts(req llm.CompletionRequest) []string {
	var out []string
	for _, m := range req.Messages {
		for _, b := range m.Content {
			if b.Type != llm.BlockToolResult {
				continue
			}
			for _, c := range b.Content {
				if c.Type == llm.BlockText {
					out = append(out, c.Text)
				}
			}
		}
	}
	return out
}

// The queue seam answers ask_user and the reply reaches the model as the
// tool result; the question (and its why) is narrated to Out even though the
// session never touches stdin. A queue-backed session may omit In and the
// seed — the queue counts as the attached user.
func TestSurveyAnswerQueueRepliesAskUser(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"What command proves a triage is good?","why_it_matters":"goal.command becomes the prover"}`,
		}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}

	var out strings.Builder
	var askedQuestion string
	var asks, maxRounds int
	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{
		Out: &out,
		Answer: func(question string, asks_, maxRounds_ int) string {
			askedQuestion, asks, maxRounds = question, asks_, maxRounds_
			return "make check"
		},
	}, "")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if ans.Domain.Name != "bug-triage" {
		t.Errorf("Domain.Name = %q, want bug-triage", ans.Domain.Name)
	}
	if askedQuestion != "What command proves a triage is good?" {
		t.Errorf("queued question = %q", askedQuestion)
	}
	if asks != 1 || maxRounds != DefaultMaxRounds {
		t.Errorf("asks/maxRounds = %d/%d, want 1/%d", asks, maxRounds, DefaultMaxRounds)
	}
	// The transcript records the question (and why) even without stdin.
	for _, want := range []string{"[question 1/12]", "What command proves a triage is good?", "why it matters"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("transcript missing %q; got:\n%s", want, out.String())
		}
	}
}

// An empty queued reply is an abstention, never an answer: the surveyor
// receives the nonInteractiveAskReply sentinel (so it defaults and notes the
// assumption) — the empty string must never surface as the tool result.
func TestSurveyAnswerQueueEmptyReplyAbstains(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &recordingProvider{scriptedSurveyorProvider: &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"Which trackers feed the triage queue?","why_it_matters":"dedupKey identity"}`,
		}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{
		Out:    io.Discard,
		Answer: func(string, int, int) string { return "  " }, // whitespace-only = abstained
	}, "")
	if err != nil {
		t.Fatalf("Survey: %v", err)
	}
	if ans.Domain.Name != "bug-triage" {
		t.Errorf("Domain.Name = %q, want bug-triage", ans.Domain.Name)
	}
	// The ask_user tool result handed back to the model must be the
	// NOT_AVAILABLE abstain sentinel, never "".
	var sawAbstain, sawEmpty bool
	for _, req := range prov.reqs {
		for _, txt := range toolResultTexts(req) {
			if txt == "" {
				sawEmpty = true
			}
			if strings.Contains(txt, nonInteractiveAskReply) {
				sawAbstain = true
			}
		}
	}
	if !sawAbstain {
		t.Errorf("no ask_user abstain reply reached the model; requests = %d", len(prov.reqs))
	}
	if sawEmpty {
		t.Errorf("an empty string surfaced as an ask_user tool result")
	}
}

// The queue takes precedence over Interactive: with Answer set, the session
// never touches stdin — In may be nil even with Interactive true (which
// would be a configuration error without the queue).
func TestSurveyAnswerQueuePrecedesInteractive(t *testing.T) {
	ctx := surveyCtx(t)
	prov := &scriptedSurveyorProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "ask_user",
			input: `{"question":"Who triages a bug report?"}`,
		}}},
		{tools: []fakeToolUse{{name: "submit_answers", input: submitInput(t, surveyAnswers())}}},
		{text: "done"},
	}}

	ans, err := NewSurveyor(prov).Survey(ctx, SurveyIO{
		In:          nil, // would fail validation if the stdin path were taken
		Out:         io.Discard,
		Interactive: true,
		Answer:      func(string, int, int) string { return "the on-call engineer" },
	}, "")
	if err != nil {
		t.Fatalf("Survey with Answer set and nil In: %v", err)
	}
	if ans == nil || ans.Domain.Name != "bug-triage" {
		t.Errorf("answers = %+v", ans)
	}
}
