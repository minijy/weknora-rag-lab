package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type stubReviewKnowledgeService struct {
	interfaces.KnowledgeService
	queueItems      []*types.Knowledge
	report          *service.KnowledgeParseReportResponse
	reviewCalled    bool
	reviewDecision  string
	reviewAttempt   int
	reviewManifest  string
	reviewReason    string
	reviewReviewer  string
	returnedDetails *types.Knowledge
}

func (s *stubReviewKnowledgeService) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return &types.Knowledge{ID: "doc-1", TenantID: 7, KnowledgeBaseID: "kb-1"}, nil
}

func (s *stubReviewKnowledgeService) GetKnowledgeByID(context.Context, string) (*types.Knowledge, error) {
	if s.returnedDetails != nil {
		return s.returnedDetails, nil
	}
	return &types.Knowledge{ID: "doc-1", TenantID: 7, KnowledgeBaseID: "kb-1", EnableStatus: "enabled"}, nil
}

func (s *stubReviewKnowledgeService) ListKnowledgeReviewQueue(_ context.Context, _ string, _, _ int) ([]*types.Knowledge, error) {
	return s.queueItems, nil
}

func (s *stubReviewKnowledgeService) GetKnowledgeParseReport(_ context.Context, _ string) (*service.KnowledgeParseReportResponse, error) {
	return s.report, nil
}

func (s *stubReviewKnowledgeService) ReviewKnowledgeDocument(
	_ context.Context, _ string, attempt int, manifestSHA256 string, _ int, decision, reason, reviewerID string,
) error {
	s.reviewCalled = true
	s.reviewAttempt = attempt
	s.reviewManifest = manifestSHA256
	s.reviewDecision = decision
	s.reviewReason = reason
	s.reviewReviewer = reviewerID
	return nil
}

func TestKnowledgeReviewAndParseReportHandlers(t *testing.T) {
	sha := strings.Repeat("b", 64)
	kg := &stubReviewKnowledgeService{
		queueItems: []*types.Knowledge{{ID: "doc-1", Title: "Scanned Contract", EnableStatus: "disabled"}},
		report: &service.KnowledgeParseReportResponse{
			KnowledgeID:  "doc-1",
			ParseStatus:  types.ParseStatusCompleted,
			EnableStatus: "disabled",
			ParseArtifacts: &types.KnowledgeParseArtifactState{
				SchemaVersion: "1.0",
				Attempt:       2,
				Report:        types.ParseQualityReport{Status: "manual_review", BlockCount: 1, UnresolvedBlocks: 1},
			},
			DocumentReview: &types.KnowledgeReviewState{
				Status:         types.DocumentReviewPending,
				Attempt:        2,
				ManifestSHA256: sha,
			},
		},
	}
	h := &KnowledgeHandler{
		kgService: kg,
		kbService: &stubKBService{get: func(context.Context, string) (*types.KnowledgeBase, error) {
			return &types.KnowledgeBase{ID: "kb-1", TenantID: 7}, nil
		}},
	}
	r := documentHandlerRouter()
	r.GET("/knowledge-bases/:id/knowledge/review-queue", h.GetKnowledgeReviewQueue)
	r.GET("/knowledge/:id/parse-report", h.GetKnowledgeParseReport)
	r.POST("/knowledge/:id/review", h.ReviewKnowledgeDocument)

	t.Run("GET review queue", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/knowledge-bases/kb-1/knowledge/review-queue?limit=10&offset=0", nil)
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Success bool               `json:"success"`
			Data    []*types.Knowledge `json:"data"`
			Limit   int                `json:"limit"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.True(t, body.Success)
		require.Len(t, body.Data, 1)
		require.Equal(t, 10, body.Limit)
	})

	t.Run("GET parse report", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/knowledge/doc-1/parse-report", nil)
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Success bool                                  `json:"success"`
			Data    *service.KnowledgeParseReportResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.True(t, body.Success)
		require.Equal(t, "manual_review", body.Data.ParseArtifacts.Report.Status)
		require.Equal(t, sha, body.Data.DocumentReview.ManifestSHA256)
	})

	t.Run("POST review decision", func(t *testing.T) {
		payload := `{"attempt":2,"manifest_sha256":"` + sha + `","decision":"approved","reason":"checked pages"}`
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/knowledge/doc-1/review", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.True(t, kg.reviewCalled)
		require.Equal(t, 2, kg.reviewAttempt)
		require.Equal(t, sha, kg.reviewManifest)
		require.Equal(t, "approved", kg.reviewDecision)
		require.Equal(t, "user", kg.reviewReviewer)
	})
}
