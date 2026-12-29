package types

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ParseManifestMetadataKey is the backward-compatible transport envelope used
// by docreader. Keeping the manifest in metadata avoids breaking older gRPC
// peers; the app removes it before metadata reaches chunking/model context.
const ParseManifestMetadataKey = "_weknora_parse_manifest_v1"

const MaxParseManifestBytes = 16 << 20

// ParseBlockOffsetArtifact is the artifact whose rune offsets the parser records.
const ParseBlockOffsetArtifact = "parser_markdown"

const (
	BlockStatusCompleted    = "completed"
	BlockStatusPending      = "pending"
	BlockStatusRetryable    = "retryable"
	BlockStatusFailed       = "failed"
	BlockStatusManualReview = "manual_review"
	BlockStatusSkipped      = "skipped"
)

type ParseIssue struct {
	Code      string                 `json:"code"`
	Message   string                 `json:"message"`
	Retryable bool                   `json:"retryable"`
	BlockID   string                 `json:"block_id,omitempty"`
	Details   map[string]interface{} `json:"details,omitempty"`
}

type ParseBlock struct {
	ID         string                 `json:"id"`
	Kind       string                 `json:"kind"`
	Start      int                    `json:"start"`
	End        int                    `json:"end"`
	Text       string                 `json:"text,omitempty"`
	Status     string                 `json:"status"`
	Route      string                 `json:"route"`
	Locator    map[string]interface{} `json:"locator,omitempty"`
	ParentID   string                 `json:"parent_id,omitempty"`
	Attributes map[string]interface{} `json:"attributes,omitempty"`
	Issues     []ParseIssue           `json:"issues,omitempty"`
}

type ParseQualityReport struct {
	Status           string         `json:"status"`
	Completeness     float64        `json:"completeness"`
	BlockCount       int            `json:"block_count"`
	CompletedBlocks  int            `json:"completed_blocks"`
	UnresolvedBlocks int            `json:"unresolved_blocks"`
	CountsByKind     map[string]int `json:"counts_by_kind"`
	CountsByStatus   map[string]int `json:"counts_by_status"`
	Issues           []ParseIssue   `json:"issues,omitempty"`
}

type ParseArtifactRef struct {
	Kind      string    `json:"kind"`
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256,omitempty"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

type DocumentParseManifest struct {
	SchemaVersion  string             `json:"schema_version"`
	Parser         string             `json:"parser"`
	FileName       string             `json:"file_name"`
	FileType       string             `json:"file_type"`
	Attempt        int                `json:"attempt"`
	CreatedAt      string             `json:"created_at"`
	Blocks         []ParseBlock       `json:"blocks"`
	OffsetArtifact string             `json:"offset_artifact,omitempty"`
	Report         ParseQualityReport `json:"report"`
	Artifacts      []ParseArtifactRef `json:"artifacts,omitempty"`
}

// ParseManifestFromMetadata extracts the typed manifest and removes the large
// wire-only value from ordinary document metadata.
func ParseManifestFromMetadata(metadata map[string]string) (*DocumentParseManifest, error) {
	if metadata == nil {
		return nil, nil
	}
	raw := metadata[ParseManifestMetadataKey]
	delete(metadata, ParseManifestMetadataKey)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > MaxParseManifestBytes {
		return nil, fmt.Errorf("parse manifest exceeds %d bytes", MaxParseManifestBytes)
	}
	var manifest DocumentParseManifest
	if err := json.Unmarshal([]byte(raw), &manifest); err != nil {
		return nil, fmt.Errorf("decode parse manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	manifest.RebuildReport()
	return &manifest, nil
}

func (m *DocumentParseManifest) Validate() error {
	if m == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(m.Blocks))
	for i := range m.Blocks {
		block := &m.Blocks[i]
		if block.ID == "" {
			return fmt.Errorf("parse block %d has no id", i)
		}
		if _, ok := seen[block.ID]; ok {
			return fmt.Errorf("duplicate parse block id %q", block.ID)
		}
		seen[block.ID] = struct{}{}
		if block.Start < 0 || block.End < block.Start {
			return fmt.Errorf("parse block %q has invalid range [%d,%d)", block.ID, block.Start, block.End)
		}
		if !validBlockStatus(block.Status) {
			return fmt.Errorf("parse block %q has invalid status %q", block.ID, block.Status)
		}
	}
	return nil
}

func validBlockStatus(status string) bool {
	switch status {
	case BlockStatusCompleted, BlockStatusPending, BlockStatusRetryable,
		BlockStatusFailed, BlockStatusManualReview, BlockStatusSkipped:
		return true
	default:
		return false
	}
}

// RebuildReport derives the report from blocks, making it impossible for an
// engine to claim completion while unresolved regions remain.
func (m *DocumentParseManifest) RebuildReport() {
	if m == nil {
		return
	}
	kinds, statuses := map[string]int{}, map[string]int{}
	issues := make([]ParseIssue, 0)
	completed := 0
	for _, block := range m.Blocks {
		kinds[block.Kind]++
		statuses[block.Status]++
		if block.Status == BlockStatusCompleted || block.Status == BlockStatusSkipped {
			completed++
		}
		issues = append(issues, block.Issues...)
	}
	status := "completed"
	if len(m.Blocks) == 0 {
		status = "failed"
		issues = append(issues, ParseIssue{Code: "empty_document", Message: "parser produced no blocks"})
	} else if completed != len(m.Blocks) {
		status = "partial"
	}
	if statuses[BlockStatusManualReview] > 0 {
		status = "manual_review"
	}
	m.Report = ParseQualityReport{
		Status: status, BlockCount: len(m.Blocks), CompletedBlocks: completed,
		UnresolvedBlocks: len(m.Blocks) - completed, CountsByKind: kinds,
		CountsByStatus: statuses, Issues: issues,
	}
	if len(m.Blocks) > 0 {
		m.Report.Completeness = float64(completed) / float64(len(m.Blocks))
	}
}

// EnsureBasicParseManifest supplies traceability for in-process and legacy
// parsers that do not yet emit native regions. It is intentionally
// conservative: extracted images remain pending until multimodal processing.
func (r *ReadResult) EnsureBasicParseManifest(fileName, fileType, parser string, attempt int) {
	if r == nil {
		return
	}
	if r.ParseManifest != nil {
		r.attachMissingManifestLocators()
		return
	}
	manifest := &DocumentParseManifest{
		SchemaVersion: "1.0", Parser: parser, FileName: fileName,
		FileType: fileType, Attempt: attempt, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	offset := 0
	for _, part := range strings.Split(r.MarkdownContent, "\n\n") {
		partLen := len([]rune(part))
		start := offset
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			offset += partLen + 2
			continue
		}
		end := start + partLen
		idHash := sha1.Sum([]byte(fmt.Sprintf("%d:%s", start, part)))
		textHash := sha1.Sum([]byte(part))
		kind := "text"
		if strings.HasPrefix(trimmed, "#") {
			kind = "heading"
		} else if strings.HasPrefix(trimmed, "|") && strings.Contains(trimmed, "\n|") {
			kind = "table"
		}
		manifest.Blocks = append(manifest.Blocks, ParseBlock{
			ID: "b-" + hex.EncodeToString(idHash[:6]), Kind: kind, Start: start,
			End: end, Status: BlockStatusCompleted, Route: "text",
			Attributes: map[string]interface{}{"text_sha1": hex.EncodeToString(textHash[:])},
		})
		offset = end + 2
	}
	for i, image := range r.ImageRefs {
		id := fmt.Sprintf("image-%06d", i)
		manifest.Blocks = append(manifest.Blocks, ParseBlock{
			ID: id, Kind: "image", Start: len([]rune(r.MarkdownContent)), End: len([]rune(r.MarkdownContent)),
			Status: BlockStatusPending, Route: "multimodal_classifier",
			Attributes: map[string]interface{}{"filename": image.Filename, "original_ref": image.OriginalRef},
			Issues:     []ParseIssue{{Code: "multimodal_required", Message: "image semantic analysis is pending", Retryable: true, BlockID: id}},
		})
	}
	manifest.RebuildReport()
	r.ParseManifest = manifest
	r.attachMissingManifestLocators()
}

// Match source blocks added after parser execution to missing report locators.
// Existing native regions, status, and identifiers remain authoritative.
func (r *ReadResult) attachMissingManifestLocators() {
	if len(r.SourceBlocks) == 0 {
		return
	}
	text := []rune(r.MarkdownContent)
	sourceBlocks := append([]SourceBlock(nil), r.SourceBlocks...)
	sort.SliceStable(sourceBlocks, func(i, j int) bool { return sourceBlocks[i].Start < sourceBlocks[j].Start })
	var ordered []*ParseBlock
	for i := range r.ParseManifest.Blocks {
		block := &r.ParseManifest.Blocks[i]
		if len(block.Locator) == 0 && block.Start >= 0 && block.Start < block.End && block.End <= len(text) {
			ordered = append(ordered, block)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Start < ordered[j].Start })
	sourceIndex := 0
	for _, block := range ordered {
		start, end := block.Start, block.End
		for start < end && unicode.IsSpace(text[start]) {
			start++
		}
		for end > start && unicode.IsSpace(text[end-1]) {
			end--
		}
		for sourceIndex < len(sourceBlocks) && sourceBlocks[sourceIndex].End <= start {
			sourceIndex++
		}
		if start >= end || sourceIndex == len(sourceBlocks) {
			continue
		}
		source := sourceBlocks[sourceIndex]
		if source.Start > start || source.End < end || source.Locator.Type == "" ||
			(sourceIndex+1 < len(sourceBlocks) && sourceBlocks[sourceIndex+1].Start < end) {
			continue
		}
		position := source.Locator
		position.Quote = ""
		if raw, err := json.Marshal(position); err == nil {
			_ = json.Unmarshal(raw, &block.Locator)
		}
	}
}

func (m *DocumentParseManifest) RetryableBlockIDs() []string {
	if m == nil {
		return nil
	}
	var ids []string
	for _, block := range m.Blocks {
		for _, issue := range block.Issues {
			if issue.Retryable {
				ids = append(ids, block.ID)
				break
			}
		}
	}
	sort.Strings(ids)
	return ids
}
