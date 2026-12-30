package ocr

import (
	"bytes"
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLayoutCoordinatesAndAmbiguity(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 200, 100)))
	raw := []byte(`{"result":{"ocrResults":[{"prunedResult":{"rec_texts":["2023","2024","类别甲","数量","123"],"rec_scores":[1,1,1,1,0.9],"dt_polys":[[[10,80],[30,80],[30,90],[10,90]],[[110,80],[140,80],[140,90],[110,90]],[[10,91],[190,91],[190,99],[10,99]],[[150,1],[190,1],[190,10],[150,10]],[[110,30],[130,30],[130,40],[110,40]]]}}]}}`)
	r := decodeLayout("paddleocr", raw, b.Bytes())
	if len(r) != 5 || r[4].BBox[0] != .55 {
		t.Fatalf("coordinates lost: %+v", r)
	}
	candidates := BuildChartCandidates(r)
	if len(candidates) != 1 || candidates[0].Status != "needs_review" || candidates[0].YearCandidates[0] != "ocr-1" {
		t.Fatalf("unsafe relation: %+v", candidates)
	}
	var envelope map[string]any
	json.Unmarshal(raw, &envelope)
	if len(decodeLayout("http", raw, b.Bytes())) != 0 {
		t.Fatal("invented geometry for text-only provider")
	}
	if len(BuildChartCandidates([]types.OCRTextRegion{r[4]})) != 0 {
		t.Fatal("invented chart from isolated number")
	}
}

func TestFrozenLegalFigureLayouts(t *testing.T) {
	dir := os.Getenv("OCR_LAYOUT_VALIDATION_DIR")
	if dir == "" {
		t.Skip("local frozen corpus not requested")
	}
	files, err := filepath.Glob(filepath.Join(dir, "figure-*.json"))
	if err != nil || len(files) != 8 {
		t.Fatal("expected eight frozen original figures")
	}
	for _, file := range files {
		raw, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		image, e := os.ReadFile(strings.TrimSuffix(file, ".json") + ".png")
		if e != nil {
			t.Fatal(e)
		}
		regions := decodeLayout("paddleocr", raw, image)
		if len(regions) == 0 {
			t.Fatalf("missing coordinates: %s", file)
		}
		relations := BuildChartCandidates(regions)
		for _, r := range relations {
			if r.Status != "needs_review" {
				t.Fatal("unverified chart promoted")
			}
		}
		data, _ := json.MarshalIndent(map[string]any{"regions": regions, "relations": relations, "verified": false}, "", "  ")
		if e = os.WriteFile(strings.TrimSuffix(file, ".json")+".layout-result.json", data, 0600); e != nil {
			t.Fatal(e)
		}
	}
}
