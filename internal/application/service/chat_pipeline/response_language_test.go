package chatpipeline

import "testing"

func TestQuestionLanguageDefaultIgnoresEvidenceAndUIDefault(t *testing.T) {
	for _, tc := range []struct{ q, ui, want string }{
		{"What does the Chinese regulation require?", "Chinese", "English"},
		{"这份规定要求什么？", "English", "Chinese"},
		{"12345", "Chinese", "Chinese"},
		{"Was ist hier vorgeschrieben?", "Chinese", "German"},
	} {
		if got := responseLanguageDefault(tc.q, tc.ui); got != tc.want {
			t.Fatalf("%q: %q, want %q", tc.q, got, tc.want)
		}
	}
}
