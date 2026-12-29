package chatpipeline

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type bufferedSafetyChat struct {
	openStreamChat
	text string
}

func (m *bufferedSafetyChat) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return &types.ChatResponse{Content: m.text, FinishReason: "stop"}, nil
}

func TestBufferedSafetyDecodesCitationsExactlyOnce(t *testing.T) {
	for _, tc := range []struct{ mode, raw, want string }{
		{"anonymize", `Contact person@example.test. <ref id="chunk://1"/>`, `Contact [REDACTED].`},
		{"warn", `Contact person@example.test. <ref id="chunk://1"/>`, `Contact person@example.test.`},
		{"review", `The condition is stated here. <ref id="chunk://1"/>`, `The condition is stated here.`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("WEKNORA_RAG_GUARDRAILS", tc.mode)
			t.Setenv("WEKNORA_RAG_ENFORCE_QUALITY", "")
			bus := &syncEventBus{}
			manage := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: "What is the condition?"}}
			manage.UserContent = manage.Query
			manage.MergeResult = []*types.SearchResult{{ID: "d031ea1c-1ea0-4cc0-9a77-2267d292a6f7", KnowledgeID: "manual", KnowledgeBaseID: "ee317bc0-bb87-4b36-866f-baf9ce6a5210", Content: "The condition is stated here.", KnowledgeTitle: "Manual"}}
			manage.EventBus = bus
			model := &bufferedSafetyChat{text: tc.raw}
			plugin := &PluginChatCompletionStream{modelService: &stubModelService{model: model}}
			require.Nil(t, plugin.OnEvent(t.Context(), types.CHAT_COMPLETION_STREAM, manage, func() *PluginError { return nil }))
			require.Eventually(t, func() bool {
				for _, e := range bus.finalAnswerEvents() {
					if e.Done {
						return true
					}
				}
				return false
			}, time.Second, 5*time.Millisecond)
			visible := strings.Join(bus.finalAnswerContents(), "")
			require.Contains(t, visible, tc.want)
			require.Contains(t, visible, `chunk_id="d031ea1c-1ea0-4cc0-9a77-2267d292a6f7"`)
			require.NotContains(t, visible, "chunk://")
			require.Equal(t, 1, strings.Count(visible, "<kb "))
			if tc.mode == "anonymize" {
				require.NotContains(t, visible, "person@example.test")
			}
		})
	}
}

// Replays stored final model outputs through the actual buffered SSE path.
// Requires only local fixtures; no retrieval provider or new model call.
func TestBufferedSafetyCapturedOutputs(t *testing.T) {
	path := os.Getenv("WEKNORA_BUFFERED_CAPTURE_REPLAY")
	if path == "" {
		t.Skip("captured output replay is opt-in")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var rows []struct {
		ID                string           `json:"id"`
		Text              string           `json:"text"`
		References        types.References `json:"references"`
		ExpectedCitations []string         `json:"expected_citations"`
	}
	require.NoError(t, json.Unmarshal(raw, &rows))
	require.Greater(t, len(rows), 10)
	handles := regexp.MustCompile(`<ref id="chunk://[0-9]+"/?>`)
	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			t.Setenv("WEKNORA_RAG_GUARDRAILS", "anonymize")
			t.Setenv("WEKNORA_RAG_ENFORCE_QUALITY", "")
			bus := &syncEventBus{}
			manage := &types.ChatManage{}
			manage.UserContent = "Captured output replay"
			manage.MergeResult = row.References
			manage.EventBus = bus
			plugin := &PluginChatCompletionStream{modelService: &stubModelService{model: &bufferedSafetyChat{text: row.Text}}}
			require.Nil(t, plugin.OnEvent(t.Context(), types.CHAT_COMPLETION_STREAM, manage, func() *PluginError { return nil }))
			require.Eventually(t, func() bool {
				for _, e := range bus.finalAnswerEvents() {
					if e.Done {
						return true
					}
				}
				return false
			}, time.Second, 5*time.Millisecond)
			visible := strings.Join(bus.finalAnswerContents(), "")
			wantCitations := len(handles.FindAllString(row.Text, -1))
			if row.ExpectedCitations != nil {
				// The registry also expands valid bare chunk://N handles. Compare
				// with captured canonical output, not only explicit <ref> tags.
				wantCitations = len(row.ExpectedCitations)
			}
			require.Equal(t, wantCitations, strings.Count(visible, "<kb "), "valid captured citations must survive anonymization")
			for _, id := range row.ExpectedCitations {
				require.Contains(t, visible, `chunk_id="`+id+`"`, "anonymization must preserve citation identity, not only its count")
			}
			if row.ID == "captured-anonymize-output" {
				require.Contains(t, visible, "[REDACTED]")
				require.NotContains(t, visible, "mnot@mnot.net")
			}
		})
	}
}

func TestContextBudgetCapturedSourceBodies(t *testing.T) {
	path := os.Getenv("WEKNORA_BUFFERED_CAPTURE_REPLAY")
	if path == "" {
		t.Skip("captured source replay is opt-in")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var rows []struct {
		ID         string           `json:"id"`
		References types.References `json:"references"`
	}
	require.NoError(t, json.Unmarshal(raw, &rows))
	estimator, _ := ragContextTokenizer()
	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			manage := &types.ChatManage{}
			manage.MergeResult = row.References
			budgetRAGContext(t.Context(), manage, ragContextMaxTokens, ragContextMaxPassages)
			sources := expandCitationSources(manage.MergeResult)
			require.LessOrEqual(t, len(sources), ragContextMaxPassages)
			total := 0
			seen := map[string]bool{}
			for _, source := range sources {
				require.False(t, seen[source.ID])
				seen[source.ID] = true
				body := getEnrichedPassageForChat(t.Context(), source)
				if estimator != nil {
					total += estimator.EstimateString(body)
				} else {
					total += len(body)
				}
			}
			require.LessOrEqual(t, total, ragContextMaxTokens)
			affordable := false
			for _, source := range expandCitationSources(row.References) {
				body := getEnrichedPassageForChat(t.Context(), source)
				n := len(body)
				if estimator != nil {
					n = estimator.EstimateString(body)
				}
				affordable = affordable || n <= ragContextMaxTokens
			}
			if affordable {
				require.NotEmpty(t, sources, "affordable recorded evidence must survive")
			}
		})
	}
}

func TestBufferedAnonymizeKeepsWebCitationPolicy(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			t.Setenv("WEKNORA_RAG_GUARDRAILS", "anonymize")
			t.Setenv("WEKNORA_RAG_ENFORCE_QUALITY", "")
			bus := &syncEventBus{}
			manage := &types.ChatManage{}
			manage.CitationEnabled = &enabled
			manage.UserContent = "What contact is listed?"
			manage.EventBus = bus
			manage.MergeResult = []*types.SearchResult{{ID: "https://example.test/reference", KnowledgeTitle: "Reference", Content: "Contact person@example.test.", ChunkType: string(types.ChunkTypeWebSearch)}}
			plugin := &PluginChatCompletionStream{modelService: &stubModelService{model: &bufferedSafetyChat{text: `Contact person@example.test. <ref id="url://1"/>`}}}
			require.Nil(t, plugin.OnEvent(t.Context(), types.CHAT_COMPLETION_STREAM, manage, func() *PluginError { return nil }))
			require.Eventually(t, func() bool {
				for _, e := range bus.finalAnswerEvents() {
					if e.Done {
						return true
					}
				}
				return false
			}, time.Second, 5*time.Millisecond)
			visible := strings.Join(bus.finalAnswerContents(), "")
			require.Contains(t, visible, "[REDACTED]")
			require.NotContains(t, visible, "person@example.test")
			if enabled {
				require.Contains(t, visible, `<web url="https://example.test/reference"`)
			} else {
				require.NotContains(t, visible, "<web")
			}
		})
	}
}
