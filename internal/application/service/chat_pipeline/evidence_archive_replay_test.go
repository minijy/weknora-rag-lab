package chatpipeline

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// Workspace-only driver. It checks byte-level evidence transport, not semantics.
func TestArchivedFiveEvidenceTransport(t *testing.T) {
	path := os.Getenv("WEKNORA_EVIDENCE_ARCHIVE")
	if path == "" {
		t.Skip("workspace-only archived replay")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID           string         `json:"id"`
		Question     string         `json:"question"`
		Answer       string         `json:"answer"`
		Evidence     string         `json:"evidence"`
		OldContext   string         `json:"old_context"`
		Messages     []chat.Message `json:"messages"`
		EvidenceHash string         `json:"evidence_sha256"`
	}
	if err = json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatal("changed frozen denominator")
	}
	t.Setenv("WEKNORA_RAG_ENFORCE_QUALITY", "true")
	t.Setenv("WEKNORA_EVALUATION_JUDGE_MODEL_ID", "judge")
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "")
	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			if fmt.Sprintf("%x", sha256.Sum256([]byte(row.Evidence))) != row.EvidenceHash {
				t.Fatal("changed frozen evidence")
			}
			cm := &types.ChatManage{}
			cm.Query, cm.ChatModelID, cm.RenderedContexts = row.Question, "generator", row.OldContext
			freezeLiteralGenerationEvidence(cm, row.Evidence, row.Messages)
			if cm.GenerationEvidence != row.Evidence {
				t.Fatal("archive evidence absent from actual request")
			}
			model := &evidenceTransportModel{}
			response := &types.ChatResponse{Content: row.Answer}
			reviewRAGAnswer(context.Background(), &stubModelService{model: model}, cm, response)
			if len(model.judgements) != 1 {
				t.Fatal("judge input not captured")
			}
			got := model.judgements[0]
			if got["context"] != row.Evidence || got["answer"] != row.Answer || got["question"] != row.Question {
				t.Fatal("judge inputs changed")
			}
			if got["context"] == row.OldContext {
				t.Fatal("legacy context reused")
			}
			t.Logf("actual_evidence_bytes=%d sha256=%s; answer unchanged; old context excluded", len([]byte(row.Evidence)), row.EvidenceHash)
		})
	}
}
