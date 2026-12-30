package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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
	if len(state.MultimodalRegions) > 0 {
		applyMultimodalRegionResolution(state, state.MultimodalRegions, chunks, knowledge.FileHash, true)
	} else {
		applyMultimodalResolution(state, resolved, chunkCount, multimodalChunkCount)
	}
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

// imageRegionKey deliberately requires a region, never just a page/parent.
// A page may contain many unrelated images and several can share one chunk.
func imageRegionKey(loc types.SourceLocator) string {
	if loc.Type == "pdf" && loc.Page > 0 && len(loc.BBox) == 4 && loc.BBox[0] < loc.BBox[2] && loc.BBox[1] < loc.BBox[3] {
		return fmt.Sprintf("pdf:%d:%.4f:%.4f:%.4f:%.4f", loc.Page, loc.BBox[0], loc.BBox[1], loc.BBox[2], loc.BBox[3])
	}
	if loc.SourceID != "" {
		return loc.Type + ":" + loc.SourceID
	}
	return ""
}

// Project downstream evidence onto individual regions. The immutable parser
// artifact and approval record are never edited by this calculation.
func applyMultimodalRegionResolution(state *types.KnowledgeParseArtifactState, regions []types.ParseBlock, chunks []*types.Chunk, sourceHash string, finished bool) map[string]bool {
	keys := map[string][]string{}
	imageIDs := map[string]bool{}
	for _, b := range regions {
		if b.Kind != "image" || b.Status != types.BlockStatusPending {
			continue
		}
		imageIDs[b.ID] = true
		raw, _ := json.Marshal(b.Locator)
		var loc types.SourceLocator
		if json.Unmarshal(raw, &loc) == nil {
			if key := imageRegionKey(loc); key != "" {
				keys[key] = append(keys[key], b.ID)
			}
		}
	}
	resolved := map[string]bool{}
	count, multi := 0, 0
	for _, ch := range chunks {
		if ch == nil || strings.TrimSpace(ch.Content) == "" {
			continue
		}
		count++
		if ch.ChunkType != types.ChunkTypeImageOCR && ch.ChunkType != types.ChunkTypeImageCaption {
			continue
		}
		multi++
		for _, loc := range ch.SourceLocators {
			if sourceHash != "" && loc.SourceHash != sourceHash {
				continue
			}
			ids := keys[imageRegionKey(loc)]
			if len(ids) == 1 {
				resolved[ids[0]] = true
			}
		}
	}
	delta := len(resolved) - state.MultimodalResolvedBlocks
	state.Report.CompletedBlocks += delta
	state.Report.UnresolvedBlocks -= delta
	if state.Report.CountsByStatus == nil {
		state.Report.CountsByStatus = map[string]int{}
	}
	state.Report.CountsByStatus[types.BlockStatusCompleted] += delta
	state.Report.CountsByStatus[types.BlockStatusPending] -= delta
	state.MultimodalResolvedBlocks = len(resolved)
	issues := make([]types.ParseIssue, 0, len(state.Report.Issues))
	for _, issue := range state.Report.Issues {
		if imageIDs[issue.BlockID] && (issue.Code == "multimodal_required" || issue.Code == "image_processing_unresolved") {
			continue
		}
		issues = append(issues, issue)
	}
	for _, b := range regions {
		if !imageIDs[b.ID] || resolved[b.ID] {
			continue
		}
		issue := types.ParseIssue{Code: "multimodal_required", BlockID: b.ID, Message: "图片文字识别或描述尚未完成", Retryable: true}
		if finished {
			issue.Code = "image_processing_unresolved"
			issue.Message = "图片处理已结束，但未保存可用的识别文字或描述，请核对原图。"
		}
		issues = append(issues, issue)
	}
	state.Report.Issues = issues
	if state.Report.BlockCount > 0 {
		state.Report.Completeness = float64(state.Report.CompletedBlocks) / float64(state.Report.BlockCount)
	}
	if state.Report.UnresolvedBlocks == 0 && state.Report.CountsByStatus[types.BlockStatusManualReview] == 0 {
		state.Report.Status = "completed"
	} else if state.Report.CountsByStatus[types.BlockStatusManualReview] > 0 {
		state.Report.Status = "manual_review"
	} else {
		state.Report.Status = "partial"
	}
	state.FinalDocument = newFinalDocumentState(state.Report.Status, count, multi)
	return resolved
}

// attachStoredImageOCR is a read-only projection for source comparison. Parser
// offsets, original image markers and review hashes remain immutable.
func attachStoredImageOCR(blocks []types.ParseBlock, chunks []*types.Chunk, sourceHash string) {
	regions := map[string]int{}
	for _, b := range blocks {
		if b.Kind != "image" {
			continue
		}
		raw, _ := json.Marshal(b.Locator)
		var loc types.SourceLocator
		if json.Unmarshal(raw, &loc) == nil {
			if key := imageRegionKey(loc); key != "" {
				regions[key]++
			}
		}
	}
	texts := map[string]map[string]bool{}
	layouts := map[string][]types.OCRTextRegion{}
	relations := map[string][]types.ChartRelation{}
	for _, ch := range chunks {
		if ch == nil || ch.ChunkType != types.ChunkTypeImageOCR || strings.TrimSpace(ch.Content) == "" {
			continue
		}
		for _, loc := range ch.SourceLocators {
			if sourceHash != "" && loc.SourceHash != sourceHash {
				continue
			}
			key := imageRegionKey(loc)
			if key == "" || regions[key] != 1 {
				continue
			}
			if texts[key] == nil {
				texts[key] = map[string]bool{}
			}
			texts[key][ch.Content] = true
			var infos []types.ImageInfo
			if json.Unmarshal([]byte(ch.ImageInfo), &infos) == nil {
				for _, info := range infos {
					if info.OCRText == ch.Content && len(info.OCRRegions) > 0 {
						layouts[key] = info.OCRRegions
						relations[key] = info.ChartRelations
					}
				}
			}
		}
	}
	for i := range blocks {
		b := &blocks[i]
		if b.Kind != "image" {
			continue
		}
		raw, _ := json.Marshal(b.Locator)
		var loc types.SourceLocator
		if json.Unmarshal(raw, &loc) != nil {
			continue
		}
		values := texts[imageRegionKey(loc)]
		// Conflicting OCR alternatives must not be silently merged into evidence.
		if len(values) != 1 {
			continue
		}
		if b.Attributes == nil {
			b.Attributes = map[string]interface{}{}
		}
		for text := range values {
			b.Attributes["ocr_text"] = text
		}
		b.Attributes["ocr_display_mapping"] = "image_region"
		key := imageRegionKey(loc)
		if len(layouts[key]) > 0 {
			b.Attributes["ocr_regions"] = layouts[key]
			b.Attributes["chart_relations"] = relations[key]
			b.Attributes["chart_review_status"] = "needs_review"
		}
	}
}
