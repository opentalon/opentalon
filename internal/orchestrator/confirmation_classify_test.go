package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestClassifyConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, reply, response string
		want                  confirmationClassification
	}{
		{"approve", "yes please go ahead", `{"decision": "approve"}`,
			confirmationClassification{Decision: decisionApprove}},
		{"reject carries the reason", "no thanks cancel it", `{"decision": "reject", "reason": "user cancelled"}`,
			confirmationClassification{Decision: decisionReject, Reason: "user cancelled"}},
		{"amend", "assign it to the other team", `{"decision": "amend", "requests_change": true, "reason": "other assignee"}`,
			confirmationClassification{Decision: decisionAmend, RequestsChange: true, Reason: "other assignee"}},
		{"decision is normalized", "ok", `{"decision": " Approve "}`,
			confirmationClassification{Decision: decisionApprove}},
		{"code fence", "sure go for it", "```json\n{\"decision\": \"approve\"}\n```",
			confirmationClassification{Decision: decisionApprove}},
		{"line comments", "sure", "{\"decision\": \"approve\" // consent\n}",
			confirmationClassification{Decision: decisionApprove}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := classifyConfirmation(context.Background(), &capturingLLM{responses: []string{tc.response}},
				time.Second, tc.reply, "create_ticket", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("classification = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The call is a short, cheap classification: one user message, a small output
// cap and low reasoning, with the pending action, its arguments and the reply
// in the prompt.
func TestClassifyConfirmationRequest(t *testing.T) {
	llm := &capturingLLM{responses: []string{`{"decision": "amend"}`}}
	if _, err := classifyConfirmation(context.Background(), llm, time.Second,
		"check first whether it exists", "create_category", map[string]string{"name": "Tools"}); err != nil {
		t.Fatal(err)
	}
	req := llm.requests[0]
	if len(req.Messages) != 1 || req.MaxTokens != confirmationClassifyMaxTokens || req.ReasoningEffort != "low" {
		t.Fatalf("request = %+v, want one message, the output cap and low reasoning", req)
	}
	prompt := req.Messages[0].Content
	for _, want := range []string{
		`Pending action: "create_category"`,
		"- name: Tools",
		`"check first whether it exists"`,
		`another instruction (e.g. "check`,
		"or a question",
		`"amend" when the reply asks for anything`,
		"never shown to the user",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("classifier prompt lacks %q", want)
		}
	}
	if strings.Contains(prompt, "a question, or you are not confident") {
		t.Error("classifier prompt sends a question to reject")
	}
}

// An LLM error, an answer that does not parse, a decision that is none of the
// three and a timeout are errors that come with reject, never with approve.
func TestClassifyConfirmationFailuresReject(t *testing.T) {
	for _, tc := range []struct {
		name    string
		llm     LLMClient
		wantErr string
	}{
		{"llm error", &capturingLLM{}, "no more responses"},
		{"malformed answer", &capturingLLM{responses: []string{"I cannot determine that"}}, "parse"},
		{"unknown decision", &capturingLLM{responses: []string{`{"decision": "maybe"}`}}, "unusable decision"},
		{"empty decision", &capturingLLM{responses: []string{`{"decision": "", "reason": "unsure"}`}}, "unusable decision"},
		{"timeout", newBlockingLLM(""), "deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			got, err := classifyConfirmation(context.Background(), tc.llm, 50*time.Millisecond, "hmm", "create_ticket", nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want one naming %q", err, tc.wantErr)
			}
			if got.Decision != decisionReject {
				t.Errorf("Decision = %q, want %q", got.Decision, decisionReject)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				t.Errorf("classify took %s, want it bounded by its timeout", elapsed)
			}
		})
	}
}

func TestExtractJSON(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`{"type": "direct"}`, `{"type": "direct"}`},
		{"```json\n{\"type\": \"direct\"}\n```", `{"type": "direct"}`},
		{"```\n{\"type\": \"direct\"}\n```", `{"type": "direct"}`},
		{"  {\"type\": \"direct\"}  ", `{"type": "direct"}`},
		{"```json\n{\"key\": \"val\", // a comment\n\"num\": 1}\n```", "{\"key\": \"val\", \n\"num\": 1}"},
		{`{"url": "https://example.com"}`, `{"url": "https://example.com"}`},
		{`{"q": "say \"//\" twice"} // note`, `{"q": "say \"//\" twice"} `},
	} {
		if got := extractJSON(tt.input); got != tt.want {
			t.Errorf("extractJSON(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
