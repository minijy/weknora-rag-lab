package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

func TestStandaloneOCRActionUsesProviderAndExistingValidation(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	// A nil VLM proves the OCR action cannot silently call the vision model.
	for _, tt := range []struct {
		text string
		ok   bool
	}{{"第七条 License required: £5.78", true}, {"Article 8: all conditions are required.", true}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, `{"text":%q}`, tt.text) }))
		r := ocrRunContext(nil)
		r.vlmCfg.OCRProvider = "http"
		r.ocrConfig = config.OCRConfig{HTTP: config.OCRServiceConfig{Endpoint: server.URL}}
		if err := runOCRAction(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		if r.out["ocr.provider"] != "http" {
			t.Fatal("provider missing from trace")
		}
		if tt.ok && r.imageInfo.OCRText != tt.text {
			t.Fatalf("text lost: %q; outcome %v", r.imageInfo.OCRText, r.out)
		}
		server.Close()
	}
}
func TestStandaloneOCRFailureDoesNotFallBackToVLM(t *testing.T) {
	r := ocrRunContext(nil)
	r.vlmCfg.OCRProvider = "paddleocr"
	if err := runOCRAction(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if r.out[keyOCRResult] != "failed" || r.out[keyOCRErrorCode] != "OCR_REQUEST_FAILED" || r.imageInfo.OCRText != "" {
		t.Fatalf("failure hidden: %v", r.out)
	}
}

func TestStandaloneOCRPersistsThroughImagePipeline(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"text":"Article 7: License required. 许可费 £5.78。"}`)
	}))
	defer server.Close()
	for _, caption := range []bool{false, true} {
		repo := &attrsChunkRepo{}
		svc := newAttrsTestService(&attrsFileService{body: testPNG(t)}, repo)
		svc.ocrConfig = config.OCRConfig{HTTP: config.OCRServiceConfig{Endpoint: server.URL}}
		model := &attrsFakeVLM{reply: func(prompt string, _ int) (string, error) {
			if prompt == vlmOCRPrompt || prompt == vlmOCRScannedPDFPrompt {
				t.Fatal("standalone OCR called VLM")
			}
			return "A legal document screenshot.", nil
		}}
		out := types.JSONMap{}
		err := svc.processImage(context.Background(), &types.ImageMultimodalPayload{
			ImageURL: "local://test.png", ImagePipelineParams: map[string]any{manualCaptionKey: caption, manualOCRKey: true},
		}, model, types.VLMConfig{OCRProvider: "http"}, noopSpanTracker{}, out)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, chunk := range repo.created {
			if chunk.ChunkType == types.ChunkTypeImageOCR {
				found = true
				if chunk.Content != "Article 7: License required. 许可费 £5.78。" {
					t.Fatalf("OCR text changed: %q", chunk.Content)
				}
			}
		}
		if !found {
			t.Fatalf("OCR chunk not persisted: %v", out)
		}
		wantCalls := 0
		if caption {
			wantCalls = 1
		}
		if len(model.calls) != wantCalls {
			t.Fatalf("vision calls: %d, want %d", len(model.calls), wantCalls)
		}
	}
}

type savedOCRModelService struct {
	interfaces.ModelService
	model *types.Model
}

func (s *savedOCRModelService) GetModelByID(ctx context.Context, id string) (*types.Model, error) {
	if types.MustTenantIDFromContext(ctx) != s.model.TenantID || id != s.model.ID {
		return nil, ErrModelNotFound
	}
	return s.model, nil
}
func TestOCRSavedModelFlowsToChunksAndRejectsAnotherTenant(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer saved-tenant-secret" {
			t.Error("wrong stored credentials")
		}
		fmt.Fprint(w, `{"text":"第七条 License required. £5.78"}`)
	}))
	defer server.Close()
	repo := &attrsChunkRepo{}
	svc := newAttrsTestService(&attrsFileService{body: testPNG(t)}, repo)
	svc.modelService = &savedOCRModelService{model: &types.Model{ID: "ocr-saved", TenantID: 1, Type: types.ModelTypeOCR, Source: types.ModelSourceRemote, Parameters: types.ModelParameters{Provider: "http", BaseURL: server.URL, APIKey: "saved-tenant-secret"}}}
	payload := &types.ImageMultimodalPayload{ImageURL: "local://test.png", ImagePipelineParams: map[string]any{manualCaptionKey: false, manualOCRKey: true}}
	out := types.JSONMap{}
	cfg := types.VLMConfig{OCRProvider: "model", OCRModelID: "ocr-saved"}
	ctx := types.WithExecutionTenant(context.Background(), 1)
	if err := svc.processImage(ctx, payload, nil, cfg, noopSpanTracker{}, out); err != nil {
		t.Fatal(err)
	}
	if len(repo.created) != 1 || repo.created[0].ChunkType != types.ChunkTypeImageOCR || repo.created[0].Content != "第七条 License required. £5.78" {
		t.Fatalf("wrong chunks: %#v", repo.created)
	}
	if out["ocr.model_id"] != "ocr-saved" {
		t.Fatal("model id missing from trace")
	}
	err := svc.processImage(types.WithExecutionTenant(context.Background(), 2), payload, nil, cfg, noopSpanTracker{}, types.JSONMap{})
	if err == nil {
		t.Fatal("another tenant read OCR service")
	}
	if requests != 1 {
		t.Fatal("cross-tenant request reached provider")
	}
}

func TestOCROnlyConfigRequiresCaptionDisabled(t *testing.T) {
	eff := types.EffectiveProcessConfig{EnableMultimodel: true, VLMConfig: types.VLMConfig{Enabled: true, OCRProvider: "model", OCRModelID: "ocr-1"}, ImagePipelineID: types.ImagePipelineDefault}
	if err := validateOCROnlyConfig(eff); err == nil {
		t.Fatal("caption without VLM accepted")
	}
	eff.ImagePipelineParams = map[string]any{"default.caption_enabled": false, "default.ocr_enabled": true}
	if err := validateOCROnlyConfig(eff); err != nil {
		t.Fatal(err)
	}
	eff.ImagePipelineID = types.ImagePipelineSmartOCR
	if err := validateOCROnlyConfig(eff); err == nil {
		t.Fatal("observation without VLM accepted")
	}
}
