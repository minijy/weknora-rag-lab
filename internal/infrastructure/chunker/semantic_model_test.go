package chunker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSemanticAutoKeepsProtectedBlocksAndUsesValidatedProse(t *testing.T) {
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct{ Breaks []int }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Breaks) < 4 {
			t.Errorf("invalid semantic request: %+v, %v", request, err)
			http.Error(w, "bad request", 400)
			return
		}
		scores := make([]float64, len(request.Breaks))
		scores[1] = 1
		_ = json.NewEncoder(w).Encode(scores)
	}))
	defer backend.Close()
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 100, ChunkOverlap: 10, SemanticModelURL: backend.URL}
	protected := "第十二条" + strings.Repeat("这是一条需要完整保留的规则。", 20)
	splitAuto(protected, cfg)
	if calls != 0 {
		t.Fatalf("protected block called semantic model %d times", calls)
	}
	body := strings.Repeat("A fuel tank feeds a separate backup system through a dedicated isolation valve,\nwhich is manually checked before the next service. ", 9)
	chunks := splitAuto(body, cfg).Children
	if calls != 1 {
		t.Fatalf("expected one call to semantic model, got %d, decision=%+v", calls, chunks[0].AutoDecision)
	}
	var rows []Chunk
	for _, chunk := range chunks {
		rows = append(rows, chunk.Chunk)
	}
	if why := validateAuto([]rune(body), rows, cfg.ChunkSize); why != "" {
		t.Fatal(why)
	}
	if !slices.ContainsFunc(chunks[0].AutoDecision.Attempts, func(a AutoAttempt) bool {
		return a.Strategy == "semantic"
	}) {
		t.Fatal("missing semantic decision")
	}
}

func TestSemanticProseDoesNotSplitAbbreviation(t *testing.T) {
	text := []rune("The technician checked tank No. 2. It was empty.")
	points := strictProseBreaks(text)
	if len(points) != 2 || string(text[:points[0]]) != "The technician checked tank No. 2." {
		t.Fatalf("unexpected sentence breaks: %v", points)
	}
}

func TestAutoRankedWindowsPrefersQualifiedBoundary(t *testing.T) {
	body := []rune(strings.Repeat("a", 180))
	cuts := []int{65, 90, 130, 160}
	plain, _ := autoWindows(body, "", 100, 0, cuts, false)
	ranked, forced := sentenceAlignedWindows(body, "", 100, 0, cuts, map[int]float64{65: 0.4})
	if forced || plain[0].End != 90 || ranked[0].End != 65 || validateAuto(body, ranked, 100) != "" {
		t.Fatalf("plain=%+v ranked=%+v forced=%v", plain, ranked, forced)
	}
}

func TestSemanticBackendFailureKeepsValidProse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 100, ChunkOverlap: 10, SemanticModelURL: server.URL}
	body := strings.Repeat("A fuel tank feeds a separate backup system through a dedicated isolation valve,\nwhich is manually checked before the next service. ", 9)
	result := splitAuto(body, cfg).Children
	rows := make([]Chunk, 0, len(result))
	for _, row := range result {
		rows = append(rows, row.Chunk)
	}
	if failure := validateAuto([]rune(body), rows, cfg.ChunkSize); failure != "" {
		t.Fatal(failure)
	}
	if !slices.Contains(result[0].AutoDecision.Attempts, AutoAttempt{Strategy: "semantic", Reason: "semantic_backend_error"}) {
		t.Fatalf("missing fallback reason: %+v", result[0].AutoDecision)
	}
}

func TestMixedHeadingScoresProseWithoutSendingCaption(t *testing.T) {
	calls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Text   string
			Breaks []int
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Text, "caption") || strings.Contains(request.Text, "# Mission") {
			t.Errorf("protected content leaked into prose input: %q", request.Text)
		}
		scores := make([]float64, len(request.Breaks))
		scores[1] = 1
		_ = json.NewEncoder(w).Encode(scores)
	}))
	defer backend.Close()
	head := "# Mission\n\n| ![diagram](image.jpg) | caption |\n\n"
	prose := strings.Repeat("A fuel cell generates power. The crew conserves water. ", 10)
	body := head + prose
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 120, ChunkOverlap: 10, SemanticModelURL: backend.URL}
	chunks := splitAuto(body, cfg).Children
	var rows []Chunk
	for _, chunk := range chunks {
		rows = append(rows, chunk.Chunk)
	}
	if calls != 1 || validateAuto([]rune(body), rows, cfg.ChunkSize) != "" {
		t.Fatalf("model calls=%d, chunks=%+v", calls, chunks)
	}
	if chunks[0].AutoDecision.Signal != "markdown_protected_subblock" || !strings.Contains(chunks[0].Content, "caption") {
		t.Fatalf("caption did not retain its protected block: %+v", chunks[0])
	}
}

func TestRetainReferencedSentencePreservesCompleteAntecedent(t *testing.T) {
	first := "A previous mission operated a prototype instrument."
	second := "An engineering trial on the instrument confirmed the tolerance."
	text := []rune(first + " " + second)
	cut := len([]rune(first))
	rows := []Chunk{
		{Content: first, Start: 0, End: cut},
		{Content: " " + second, Start: cut, End: len(text)},
	}
	decision := &AutoDecision{}
	rows = retainReferencedSentence(text, rows, []int{0, cut, len(text)}, 128, decision)
	if rows[1].Content != string(text) || len(decision.Attempts) != 1 {
		t.Fatalf("cross-sentence evidence missing: %+v", rows[1])
	}
}

func TestNumberedProcedureRecognizesCompactChineseItems(t *testing.T) {
	if !isNumberedProcedure("1.随访用药。\n2.记录检查结果。") ||
		isNumberedProcedure("The list contains 1.5 units.\n2.75 units were consumed.") {
		t.Fatal("misclassified procedure numbering")
	}
}

func TestReferencedSentenceGetsBoundedBridgeWhenWindowIsFull(t *testing.T) {
	lead := "Power was rationed. "
	first := "A previous mission tested a spare instrument."
	second := " An engineering trial on the instrument proved the tolerance."
	tail := strings.Repeat(" Later checks confirmed it.", 3)
	text := []rune(lead + first + second + tail)
	start, cut, end := len(lead), len(lead+first), len(lead+first+second)
	rows := []Chunk{{Content: string(text[:cut]), Start: 0, End: cut},
		{Content: string(text[cut:]), Start: cut, End: len(text)}}
	decision := &AutoDecision{}
	result := retainReferencedSentence(text, rows, []int{start, cut, end, len(text)}, 150, decision)
	if len(result) != 3 || result[1].Content != first+second || result[2].Content != rows[1].Content ||
		validateAuto(text, result, 150) != "" {
		t.Fatalf("unexpected bridge: %+v", result)
	}
}

func TestGeoJSONContextKeepsPropertiesWithinOneFeature(t *testing.T) {
	text := "```json\n{\"features\":{\"0\":{\"type\":\"Feature\",\"properties\":{\"mag\":7.1,\"place\":\"Example Basin\"}}}}\n```"
	rows := splitAuto(text, SplitterConfig{Strategy: StrategyAuto, ChunkSize: 512, ChunkOverlap: 80}).Children
	for _, row := range rows {
		if strings.Contains(row.ContextHeader, "mag: 7.1; place: Example Basin") && strings.Contains(row.ContextHeader, "/features/0") {
			return
		}
	}
	t.Fatalf("missing feature-specific context: %+v", rows)
}
