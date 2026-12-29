package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

type evidenceJudgeChat = chat.Chat

type evaluationEvidenceRecorder struct {
	evidenceJudgeChat
	inputs []map[string]string
}

func (r *evaluationEvidenceRecorder) Chat(_ context.Context, messages []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	var input map[string]string
	if err := json.Unmarshal([]byte(messages[1].Content), &input); err != nil {
		return nil, err
	}
	r.inputs = append(r.inputs, input)
	return &types.ChatResponse{Content: `{"claims":[]}`}, nil
}
func TestIndependentJudgeUsesGenerationSnapshotOnly(t *testing.T) {
	cm := &types.ChatManage{}
	cm.GenerationEvidence = "actual request sources"
	cm.RenderedContexts = "old context with extra descriptions"
	recorder := &evaluationEvidenceRecorder{}
	if _, err := judgeGeneratedAnswer(context.Background(), recorder, "question", "unchanged answer", cm); err != nil {
		t.Fatal(err)
	}
	if len(recorder.inputs) != 1 || recorder.inputs[0]["context"] != cm.GenerationEvidence || recorder.inputs[0]["answer"] != "unchanged answer" {
		t.Fatal("independent judge input mismatch")
	}
	cm.GenerationEvidence = ""
	if _, err := judgeGeneratedAnswer(context.Background(), recorder, "question", "unchanged answer", cm); err == nil {
		t.Fatal("missing snapshot silently scored")
	}
	if len(recorder.inputs) != 1 {
		t.Fatal("missing snapshot sent old context to judge")
	}
}
