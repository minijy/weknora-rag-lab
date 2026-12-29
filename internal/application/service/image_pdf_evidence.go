package service

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

var ambiguousPackageLabel = regexp.MustCompile(`\bT0-\d{2,3}\b`)

func hasBoxedPDFSource(locators types.SourceLocators) bool {
	for _, locator := range locators {
		if locator.Type == types.SourceLocatorPDF && locator.Page > 0 && len(locator.BBox) == 4 {
			return true
		}
	}
	return false
}

func emptyPDFDescription(text string) bool {
	switch strings.Trim(strings.ToLower(strings.TrimSpace(text)), "[].") {
	case "", "decorative", "no text content", "no relevant content":
		return true
	default:
		return false
	}
}

func verifiedRankMapText(evidence *types.PDFFigureEvidence) string {
	var result strings.Builder
	if evidence.MapLevel == "region" {
		result.WriteString("Regional streamflow rank map.")
	} else {
		result.WriteString("Streamflow rank map.")
	}
	if evidence.ReviewReason != "" {
		result.WriteString(" Unverified spatial rank assignments are pending review.")
	}
	if len(evidence.MappedRanks) > 0 {
		names := make([]string, 0, len(evidence.MappedRanks))
		for name := range evidence.MappedRanks {
			names = append(names, name)
		}
		sort.Strings(names)
		result.WriteString("\n\nRanks matched to mapped boundaries:")
		for _, name := range names {
			label := name
			if territory := evidence.TerritoryNames[name]; territory != "" {
				label = territory
			}
			fmt.Fprintf(&result, "\n- %s (%s)", label, evidence.MappedRanks[name].Rank)
		}
	}
	if len(evidence.PrintedCallouts) > 0 {
		labels := make([]string, 0, len(evidence.PrintedCallouts))
		for label := range evidence.PrintedCallouts {
			labels = append(labels, label)
		}
		sort.Strings(labels)
		result.WriteString("\n\nExplicitly printed callouts:")
		for _, label := range labels {
			fmt.Fprintf(&result, "\n- %s (%s)", label, evidence.PrintedCallouts[label])
		}
	}
	return result.String()
}

func (r *runContext) applyPDFFigureEvidence(ctx context.Context) {
	evidence := r.payload.PDFFigureEvidence
	if evidence != nil && evidence.Kind == "rank_map" {
		// Only source-derived polygon matches and printed callouts can enter
		// the caption; the manifest records any remaining ambiguity.
		r.imageInfo.Caption = verifiedRankMapText(evidence)
		r.imageInfo.OCRText = ""
		if evidence.ReviewReason != "" {
			r.out["pdf_figure.review_reason"] = evidence.ReviewReason
		}
		return
	}
	if evidence != nil && evidence.Kind == "package_labels" {
		normalize := func(text string) string {
			return ambiguousPackageLabel.ReplaceAllStringFunc(text, func(label string) string {
				if canonical := evidence.CanonicalLabels[label]; canonical != "" {
					return canonical
				}
				return label
			})
		}
		r.imageInfo.Caption = normalize(r.imageInfo.Caption)
		r.imageInfo.OCRText = normalize(r.imageInfo.OCRText)
		if evidence.ReviewReason != "" {
			r.out["pdf_figure.review_reason"] = evidence.ReviewReason
		}
	}
	// A boxed photo can carry useful evidence even if no OCR text exists.
	// Respect a pipeline that explicitly skipped the caption action.
	captionAttempted := r.out[keyCaptionResult] == "done" || r.out[keyCaptionResult] == "empty" ||
		r.out[keyObservationCaptionResult] == "done" || r.out[keyObservationCaptionResult] == "empty"
	if !captionAttempted || !emptyPDFDescription(r.imageInfo.Caption) {
		return
	}
	language := strings.TrimSpace(r.vlmCfg.DescriptionLanguage)
	if language == "" {
		language = types.LanguageNameFromContext(ctx)
	}
	description, err := r.predictCaption(ctx,
		"Describe the visibly identifiable scene, objects and their relative positions in "+language+
			". A real photograph without text still carries evidence. Avoid inferring unseen identities or locations. "+
			"Reply [unconfirmed] if the visible content cannot be described reliably.",
		"pdf_figure_description_retry")
	description = strings.TrimSpace(description)
	if err != nil || emptyPDFDescription(description) || strings.EqualFold(description, "[unconfirmed]") {
		r.imageInfo.Caption = ""
		r.out["pdf_figure.review_reason"] = "photo_description_unconfirmed"
		return
	}
	r.imageInfo.Caption = description
	r.out["pdf_figure.description_retry"] = "described"
}
