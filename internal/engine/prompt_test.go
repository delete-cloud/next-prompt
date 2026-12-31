package engine

import (
	"strings"
	"testing"
)

// Guard the generation contract separately from the filter's behavior tests.
func TestNextStepPrompt(t *testing.T) {
	for _, rule := range []string{
		"concrete follow-up", "read-only check", "Never approve or authorize high-risk work",
		"Do not turn an offered option into a decision", "or invent a result",
		"Never expand the scope", "Never claim a manual check passed",
		"generic questions", "agent voice", "One short sentence", "<next>NONE</next>",
	} {
		if !strings.Contains(systemPrompt, rule) {
			t.Errorf("missing next-step instruction %q", rule)
		}
	}
	for _, conflict := range []string{"a question back to the agent", "a plain go-ahead"} {
		if strings.Contains(systemPrompt, conflict) {
			t.Errorf("conflicting instruction %q", conflict)
		}
	}
}
