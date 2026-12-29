package service

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// reconcileMultimodalParseReport advances pending image regions only when the
// downstream pipeline actually persisted OCR or caption content. The resolved
// count makes this idempotent under duplicate post-process deliveries.
func (s *KnowledgePostProcessService) reconcileMultimodalParseReport(
	ctx context.Context,
	knowledge *types.Knowledge,
	chunks []*types.Chunk,
	attempt int,
	reviewPolicy string,
) error {
	state, err := knowledge.ParseArtifactState()
	if err != nil || state == nil {
		return err
	}
	if state.Attempt > 0 && attempt > 0 && state.Attempt != attempt {
		return nil
	}

	resolvedParents := make(map[string]struct{})
	chunkCount := 0
	multimodalChunkCount := 0
	for _, chunk := range chunks {
		if chunk == nil || chunk.Content == "" {
			continue
		}
		chunkCount++
		if chunk.ChunkType == types.ChunkTypeImageOCR || chunk.ChunkType == types.ChunkTypeImageCaption {
			multimodalChunkCount++
			if chunk.ParentChunkID != "" {
				resolvedParents[chunk.ParentChunkID] = struct{}{}
			}
		}
	}
	resolved := len(resolvedParents)
	applyMultimodalResolution(state, resolved, chunkCount, multimodalChunkCount)
	if err := knowledge.SetParseArtifactState(state); err != nil {
		return err
	}
	if requireReview, _ := types.ShouldRequireDocumentReview(reviewPolicy, state.Report, false); requireReview {
		manifestSHA := ""
		for _, art := range state.Artifacts {
			if art.Kind == "parse_manifest" {
				manifestSHA = art.SHA256
				break
			}
		}
		targetAttempt := state.Attempt
		if targetAttempt <= 0 {
			targetAttempt = attempt
		}
		if targetAttempt > 0 {
			if err := knowledge.SubmitDocumentReviewAttempt(
				targetAttempt, manifestSHA, state.Artifacts, time.Now().UTC(),
			); err != nil {
				return err
			}
			knowledge.EnableStatus = "disabled"
		}
	}
	return s.knowledgeRepo.UpdateKnowledge(ctx, knowledge)
}

// applyMultimodalResolution is the deterministic quality-gate transition. It
// is kept separate from persistence so idempotency can be tested directly.
func applyMultimodalResolution(
	state *types.KnowledgeParseArtifactState,
	resolved, chunkCount, multimodalChunkCount int,
) {
	imageCount := state.Report.CountsByKind["image"]
	if resolved > imageCount {
		resolved = imageCount
	}
	if resolved <= state.MultimodalResolvedBlocks {
		state.FinalDocument = newFinalDocumentState(state.Report.Status, chunkCount, multimodalChunkCount)
		state.UpdatedAt = time.Now().UTC()
		return
	}
	delta := resolved - state.MultimodalResolvedBlocks
	remainingImages := imageCount - state.MultimodalResolvedBlocks
	if delta > remainingImages {
		delta = remainingImages
	}
	if state.Report.CountsByStatus == nil {
		state.Report.CountsByStatus = make(map[string]int)
	}
	pending := state.Report.CountsByStatus[types.BlockStatusPending]
	if delta > pending {
		delta = pending
	}
	if delta <= 0 {
		state.MultimodalResolvedBlocks = resolved
		state.FinalDocument = newFinalDocumentState(state.Report.Status, chunkCount, multimodalChunkCount)
		state.UpdatedAt = time.Now().UTC()
		return
	}

	state.MultimodalResolvedBlocks = resolved
	state.Report.CompletedBlocks += delta
	state.Report.UnresolvedBlocks -= delta
	state.Report.CountsByStatus[types.BlockStatusPending] -= delta
	state.Report.CountsByStatus[types.BlockStatusCompleted] += delta
	if state.Report.BlockCount > 0 {
		state.Report.Completeness = float64(state.Report.CompletedBlocks) / float64(state.Report.BlockCount)
	}
	if state.Report.UnresolvedBlocks == 0 {
		state.Report.Status = "completed"
		state.Report.Issues = removeResolvedMultimodalIssues(state.Report.Issues)
	}
	state.FinalDocument = newFinalDocumentState(state.Report.Status, chunkCount, multimodalChunkCount)
	state.UpdatedAt = time.Now().UTC()
}

func newFinalDocumentState(status string, chunks, multimodalChunks int) *types.FinalDocumentState {
	return &types.FinalDocumentState{
		Representation: "knowledge_chunks", Status: status, ChunkCount: chunks,
		MultimodalChunkCount: multimodalChunks, UpdatedAt: time.Now().UTC(),
	}
}

func removeResolvedMultimodalIssues(issues []types.ParseIssue) []types.ParseIssue {
	kept := issues[:0]
	for _, issue := range issues {
		if issue.Code != "multimodal_required" {
			kept = append(kept, issue)
		}
	}
	return kept
}
