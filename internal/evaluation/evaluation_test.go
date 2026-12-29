package evaluation

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFaithfulnessRequiresCoverageOfAllAnswerProse(t *testing.T) {
	for _, tc := range []struct{ name, answer, first string }{
		{"english", "Retention is 30 days. The fee is 900 dollars.", "Retention is 30 days."},
		{"chinese", "保存期限是30天。费用是900元。", "保存期限是30天。"},
		{"condition", "Retention is 30 days only if approval is obtained.", "Retention is 30 days"},
		{"number", "The values are 30 and 900.", "The values are 30 and"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"claims": []map[string]any{{"claim": tc.first, "supported": true, "evidence": tc.first}}})
			score, err := ScoreClaims(string(raw), tc.answer, tc.first)
			if err == nil || score != nil || !strings.Contains(err.Error(), "unevaluated") {
				t.Fatalf("partial judgement accepted: %v %v", score, err)
			}
		})
	}
}

func TestFaithfulnessScoresCompleteJudgementAndIgnoresCitationMarkup(t *testing.T) {
	answer := "**Retention is 30 days.** <kb doc=\"Manual\" chunk_id=\"source-id\" />\nThe fee is 900 dollars."
	raw := `{"claims":[{"claim":"Retention is 30 days.","supported":true,"evidence":"Retention is 30 days."},{"claim":"The fee is 900 dollars.","supported":false}]}`
	score, err := ScoreClaims(raw, answer, "Retention is 30 days.")
	if err != nil || score == nil || *score != 0.5 {
		t.Fatalf("complete judgement = %v, %v", score, err)
	}
}

func TestFaithfulnessDoesNotTreatEmptyJudgementAsFullScore(t *testing.T) {
	score, err := ScoreClaims(`{"claims":[]}`, "A claim that has not been checked.", "")
	if err != nil || score != nil {
		t.Fatalf("empty judgement must remain unscored, got %v %v", score, err)
	}
}
