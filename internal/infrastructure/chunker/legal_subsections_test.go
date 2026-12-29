package chunker

import (
	"strings"
	"testing"
)

func TestLegalSubsectionWindowsKeepExactCompanionClauses(t *testing.T) {
	first := "(a) A business must disclose the total price before displaying optional charges."
	second := "(b) The final amount may be displayed if consumers can distinguish it from the total price."
	heading := "§ 123.4 Pricing requirements\n\n"
	for _, tc := range []struct{ name, left, right, start string }{
		{"adjacent", first, second, first},
		{"exception", "(a) " + strings.Repeat("The relevant measure applies under the terms described ", 10) + ", except to the extent stated in this rule.", second, "except to the extent"},
		{"different section", first + "\n\n§ 123.5 Other requirements", second, ""},
		{"nonadjacent label", first, strings.Replace(second, "(b)", "(c)", 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := heading + tc.left + "\n\n" + tc.right
			source := []rune(text)
			base := ChildChunk{Chunk: Chunk{Start: 0, End: runeLen(heading), Content: heading}, ParentIndex: -1}
			result := retainLegalSubsectionWindows(source, []ChildChunk{base}, 512)
			want := 2
			if tc.start == "" {
				want = 1
			}
			if len(result) != want || result[0].Content != base.Content {
				t.Fatalf("unexpected windows: %+v", result)
			}
			if want == 2 {
				got := result[1]
				if got.Content != string(source[got.Start:got.End]) || !strings.HasPrefix(got.Content, tc.start) ||
					!strings.HasSuffix(got.Content, second) || runeLen(got.EmbeddingContent()) > 512 {
					t.Fatalf("invalid source window: %+v", got)
				}
			}
		})
	}
}

func TestLegalSubsectionWindowsRetainWrappedSentenceWithoutReplacingChunks(t *testing.T) {
	const heading = "§ 16.8 Administrative appeals.\n\n"
	const leading = "A decision must be made in writing. "
	const sentence = "The decision will notify the requester of the right to sue and of the\n" +
		"Mediation services offered by the Office of Government Information Services."
	text := heading + leading + sentence
	source := []rune(text)
	split := runeLen(heading + leading + strings.Split(sentence, "\n")[0])
	base := []ChildChunk{
		{Chunk: Chunk{Start: 0, End: split, Content: string(source[:split])}},
		{Chunk: Chunk{Start: split, End: len(source), Content: string(source[split:])}},
	}
	got := retainLegalSubsectionWindows(source, base, 512)
	if len(got) != 3 || got[0].Content != string(source[:split]) || got[2].Content != string(source[split:]) {
		t.Fatalf("existing chunks changed: %+v", got)
	}
	window := got[1]
	if window.Content != sentence || window.Content != string(source[window.Start:window.End]) ||
		window.AutoDecision.Signal != "wrapped_legal_sentence" || runeLen(window.EmbeddingContent()) > 512 {
		t.Fatalf("invalid verbatim window: %+v", window)
	}
}
