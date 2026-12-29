package service

import (
	"context"
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"os"
	"testing"
)

func TestArchivedFiveIndependentEvidenceTransport(t *testing.T) {
	path := os.Getenv("WEKNORA_EVIDENCE_ARCHIVE")
	if path == "" {
		t.Skip("workspace-only archived transport replay")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID         string `json:"id"`
		Question   string `json:"question"`
		Answer     string `json:"answer"`
		Evidence   string `json:"evidence"`
		OldContext string `json:"old_context"`
	}
	if err = json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatal("changed archive denominator")
	}
	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			cm := &types.ChatManage{}
			cm.GenerationEvidence, cm.RenderedContexts = row.Evidence, row.OldContext
			recorder := &evaluationEvidenceRecorder{}
			if _, err := judgeGeneratedAnswer(context.Background(), recorder, row.Question, row.Answer, cm); err != nil {
				t.Fatal(err)
			}
			if len(recorder.inputs) != 1 || recorder.inputs[0]["context"] != row.Evidence || recorder.inputs[0]["answer"] != row.Answer || recorder.inputs[0]["question"] != row.Question {
				t.Fatal("offline judge transport mismatch")
			}
		})
	}
}
