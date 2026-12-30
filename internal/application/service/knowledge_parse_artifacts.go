package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

// persistDocumentParseArtifacts atomically publishes the three audit outputs
// of parsing: engine output, normalized final document and region manifest.
// Object writes happen first; the knowledge row is updated last, so readers
// never observe a partially published set.
func (s *knowledgeService) persistDocumentParseArtifacts(
	ctx context.Context,
	fileSvc interfaces.FileService,
	knowledge *types.Knowledge,
	result *types.ReadResult,
	parsedMarkdown string,
	reviewPolicy string,
	multimodalPending bool,
) error {
	if knowledge == nil || result == nil || result.ParseManifest == nil {
		return nil
	}
	attempt := attemptFromCtx(ctx)
	if attempt <= 0 {
		attempt = result.ParseManifest.Attempt
	}
	if attempt <= 0 {
		attempt = 1
	}
	result.ParseManifest.Attempt = attempt
	result.ParseManifest.OffsetArtifact = types.ParseBlockOffsetArtifact
	result.ParseManifest.RebuildReport()

	type pendingArtifact struct {
		kind string
		ext  string
		data []byte
	}
	pending := []pendingArtifact{
		{kind: types.ParseBlockOffsetArtifact, ext: ".parsed.md", data: []byte(parsedMarkdown)},
		{kind: "normalized_markdown", ext: ".normalized.md", data: []byte(result.MarkdownContent)},
	}
	refs := make([]types.ParseArtifactRef, 0, 3)
	createdPaths := make([]string, 0, 3)
	boundPaths := make([]string, 0, 3)
	rollback := func() {
		if s.resourceCatalog != nil {
			for _, path := range boundPaths {
				_, _ = s.resourceCatalog.Release(ctx, path, types.ResourceOwnerKnowledge, knowledge.ID)
			}
		}
		for _, path := range createdPaths {
			_ = fileSvc.DeleteFile(ctx, path)
		}
	}
	for _, artifact := range pending {
		ref, err := saveParseArtifact(ctx, fileSvc, knowledge, attempt, artifact.kind, artifact.ext, artifact.data)
		if err != nil {
			rollback()
			return err
		}
		createdPaths = append(createdPaths, ref.Path)
		refs = append(refs, ref)
	}
	result.ParseManifest.Artifacts = append([]types.ParseArtifactRef(nil), refs...)
	manifestJSON, err := json.MarshalIndent(result.ParseManifest, "", "  ")
	if err != nil {
		rollback()
		return fmt.Errorf("encode parse manifest: %w", err)
	}
	manifestRef, err := saveParseArtifact(ctx, fileSvc, knowledge, attempt, "parse_manifest", ".manifest.json", manifestJSON)
	if err != nil {
		rollback()
		return err
	}
	createdPaths = append(createdPaths, manifestRef.Path)
	refs = append(refs, manifestRef)
	if s.resourceCatalog != nil {
		for _, ref := range refs {
			if err := s.resourceCatalog.Bind(
				ctx, ref.Path, types.ResourceOwnerKnowledge, knowledge.ID, types.ResourceRelationArtifact,
			); err != nil {
				rollback()
				return fmt.Errorf("bind %s parse artifact: %w", ref.Kind, err)
			}
			boundPaths = append(boundPaths, ref.Path)
		}
	}

	state := &types.KnowledgeParseArtifactState{
		SchemaVersion: "1.0", Attempt: attempt, Report: result.ParseManifest.Report,
		Artifacts: refs, UpdatedAt: time.Now().UTC(),
	}
	for _, block := range result.ParseManifest.Blocks {
		if block.Kind == "image" {
			state.MultimodalRegions = append(state.MultimodalRegions, types.ParseBlock{
				ID: block.ID, Kind: block.Kind, Status: block.Status, Locator: block.Locator, Issues: block.Issues,
			})
		}
	}
	if err := knowledge.SetParseArtifactState(state); err != nil {
		rollback()
		return fmt.Errorf("set parse artifact state: %w", err)
	}
	now := time.Now().UTC()
	requireReview, _ := types.ShouldRequireDocumentReview(reviewPolicy, result.ParseManifest.Report, multimodalPending)
	if requireReview {
		if err := knowledge.SubmitDocumentReviewAttempt(attempt, manifestRef.SHA256, refs, now); err != nil {
			rollback()
			return fmt.Errorf("create document review record: %w", err)
		}
	} else {
		if err := knowledge.AutoReleaseDocumentReview(
			attempt, manifestRef.SHA256, refs, "passed automated parse quality gate", now,
		); err != nil {
			rollback()
			return fmt.Errorf("release prior document review record: %w", err)
		}
	}
	if err := s.updateKnowledgeUnlessSourceReplaced(ctx, knowledge); err != nil {
		// The database result is uncertain: it may have committed and only the
		// acknowledgement failed. Never delete objects that a committed row may
		// already reference; the next retry can publish a fresh set and lifecycle
		// cleanup can collect the unreferenced one.
		return fmt.Errorf("publish parse artifact state: %w", err)
	}
	return nil
}

func saveParseArtifact(
	ctx context.Context,
	fileSvc interfaces.FileService,
	knowledge *types.Knowledge,
	attempt int,
	kind, extension string,
	data []byte,
) (types.ParseArtifactRef, error) {
	name := fmt.Sprintf("%s-parse-attempt-%d-%s-%s%s", knowledge.ID, attempt, kind, uuid.NewString(), extension)
	path, err := fileSvc.SaveBytes(ctx, data, knowledge.TenantID, name, false)
	if err != nil {
		return types.ParseArtifactRef{}, fmt.Errorf("save %s artifact: %w", kind, err)
	}
	digest := sha256.Sum256(data)
	return types.ParseArtifactRef{
		Kind: kind, Path: path, SHA256: hex.EncodeToString(digest[:]),
		Size: int64(len(data)), CreatedAt: time.Now().UTC(),
	}, nil
}
