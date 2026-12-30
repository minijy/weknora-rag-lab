package ocr

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/limiter"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

func ValidateModel(model *types.Model) error {
	if model == nil || model.Type != types.ModelTypeOCR {
		return fmt.Errorf("selected model must be an OCR model")
	}
	if model.Source != types.ModelSourceRemote {
		return fmt.Errorf("OCR models use HTTP services; deploy local engines as HTTP services")
	}
	p := model.Parameters
	if p.Provider != "paddleocr" && p.Provider != "http" {
		return fmt.Errorf("OCR provider must be paddleocr or http")
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("OCR endpoint must be a complete HTTP URL without user info, query or fragment")
	}
	if raw := p.ExtraConfig["timeout_seconds"]; raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 600 {
			return fmt.Errorf("OCR timeout_seconds must be an integer between 1 and 600")
		}
	}
	return nil
}

// RecognizeModel uses the tenant-scoped model resolved by ModelService. Model
// Parameters.Scan has already decrypted its key; DTO/list responses redact it.
func RecognizeModel(ctx context.Context, model *types.Model, image []byte) (string, error) {
	if err := ValidateModel(model); err != nil {
		return "", err
	}
	limit := model.Parameters.MaxConcurrency
	if limit <= 0 {
		limit = 1
	}
	release := limiter.GateNamedN(ctx, model.ID, model.Name, limit)
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := utils.ValidateURLForSSRF(model.Parameters.BaseURL); err != nil {
		return "", fmt.Errorf("OCR endpoint blocked by network policy")
	}
	timeout := 120
	if raw := model.Parameters.ExtraConfig["timeout_seconds"]; raw != "" {
		timeout, _ = strconv.Atoi(raw)
	}
	service := config.OCRServiceConfig{Endpoint: strings.TrimSpace(model.Parameters.BaseURL), APIKey: model.Parameters.APIKey, TimeoutSeconds: timeout, CustomHeaders: model.Parameters.CustomHeaders}
	return Recognize(ctx, model.Parameters.Provider, image, config.OCRConfig{PaddleOCR: service, HTTP: service})
}
