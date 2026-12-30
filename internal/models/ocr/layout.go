package ocr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/Tencent/WeKnora/internal/types"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"regexp"
	"sort"
	"strings"
)

type layoutSinkKey struct{}

func WithLayoutSink(ctx context.Context, sink func([]types.OCRTextRegion)) context.Context {
	return context.WithValue(ctx, layoutSinkKey{}, sink)
}
func decodeLayout(provider string, raw, input []byte) []types.OCRTextRegion {
	if provider != "paddleocr" {
		return nil
	}
	size, _, err := image.DecodeConfig(bytes.NewReader(input))
	if err != nil || size.Width <= 0 || size.Height <= 0 {
		return nil
	}
	var response struct {
		Result struct {
			Pages []struct {
				Data struct {
					Texts  []string      `json:"rec_texts"`
					Scores []float64     `json:"rec_scores"`
					Polys  [][][]float64 `json:"dt_polys"`
				} `json:"prunedResult"`
			} `json:"ocrResults"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &response) != nil || len(response.Result.Pages) != 1 {
		return nil
	}
	d := response.Result.Pages[0].Data
	if len(d.Texts) != len(d.Polys) {
		return nil
	}
	var out []types.OCRTextRegion
	for i, text := range d.Texts {
		poly := d.Polys[i]
		if len(poly) < 4 {
			continue
		}
		l, t, r, b := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
		valid := true
		for _, pt := range poly {
			if len(pt) != 2 || math.IsNaN(pt[0]) || math.IsNaN(pt[1]) || math.IsInf(pt[0], 0) || math.IsInf(pt[1], 0) {
				valid = false
				break
			}
			l = math.Min(l, pt[0])
			t = math.Min(t, pt[1])
			r = math.Max(r, pt[0])
			b = math.Max(b, pt[1])
		}
		if !valid || l < 0 || t < 0 || r > float64(size.Width)+1 || b > float64(size.Height)+1 || r <= l || b <= t {
			continue
		}
		score := 0.
		if i < len(d.Scores) {
			score = d.Scores[i]
		}
		out = append(out, types.OCRTextRegion{ID: fmt.Sprintf("ocr-%d", i), Text: text, BBox: []float64{l / float64(size.Width), t / float64(size.Height), math.Min(1, r/float64(size.Width)), math.Min(1, b/float64(size.Height))}, Score: score})
	}
	return out
}

var yearText = regexp.MustCompile(`^(19|20)[0-9]{2}$`)
var numericText = regexp.MustCompile(`^[+-]?[0-9][0-9, .]*%?$`)

// BuildChartCandidates deliberately retains ambiguity: OCR alone does not
// establish colour-series membership, axes versus values, or stacked totals.
func BuildChartCandidates(regions []types.OCRTextRegion) []types.ChartRelation {
	var years, labels []types.OCRTextRegion
	for _, r := range regions {
		s := strings.TrimSpace(r.Text)
		if yearText.MatchString(s) {
			years = append(years, r)
		} else if !numericText.MatchString(s) {
			labels = append(labels, r)
		}
	}
	if len(years) < 2 || len(labels) < 2 {
		return nil
	}
	var out []types.ChartRelation
	for _, v := range regions {
		s := strings.TrimSpace(v.Text)
		if !numericText.MatchString(s) || yearText.MatchString(s) {
			continue
		}
		rel := types.ChartRelation{ValueID: v.ID, Status: "needs_review", Reason: "OCR坐标仅支持候选关联；需核对刻度、年份、类别及图例系列，不能直接作为已确认事实"}
		x := (v.BBox[0] + v.BBox[2]) / 2
		best := math.Inf(1)
		for _, y := range years {
			dist := math.Abs((y.BBox[0]+y.BBox[2])/2 - x)
			if dist < best-.015 {
				best = dist
				rel.YearCandidates = []string{y.ID}
			} else if math.Abs(dist-best) <= .015 {
				rel.YearCandidates = append(rel.YearCandidates, y.ID)
			}
		}
		for _, label := range labels {
			if label.BBox[1] >= v.BBox[3] && x >= label.BBox[0]-.03 && x <= label.BBox[2]+.03 {
				rel.CategoryCandidates = append(rel.CategoryCandidates, label.ID)
			}
			// Legend/title candidates are bounded and ranked geometrically, not
			// asserted as the value's series.

		}
		ranked := append([]types.OCRTextRegion(nil), labels...)
		sort.SliceStable(ranked, func(i, j int) bool {
			distance := func(a types.OCRTextRegion) float64 {
				return math.Abs((a.BBox[0]+a.BBox[2])/2-x) + math.Abs((a.BBox[1]+a.BBox[3])/2-(v.BBox[1]+v.BBox[3])/2)
			}
			return distance(ranked[i]) < distance(ranked[j])
		})
		for i, label := range ranked {
			if i >= 3 {
				break
			}
			rel.MetricCandidates = append(rel.MetricCandidates, label.ID)
		}
		out = append(out, rel)
	}
	return out
}
