// Package ocr adapts standalone OCR services to the existing image OCR action.
package ocr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

const maxResponseBytes = 8 << 20

var safeTransport = utils.NewSSRFSafeTransport(utils.DefaultSSRFSafeHTTPClientConfig())

// Recognize sends bytes, not document URLs, so providers cannot fetch arbitrary
// tenant resources. Redirects are refused; errors exclude secrets and response bodies.
func Recognize(ctx context.Context, provider string, image []byte, cfg config.OCRConfig) (string, error) {
	var service config.OCRServiceConfig
	switch provider {
	case "paddleocr":
		service = cfg.PaddleOCR
	case "http":
		service = cfg.HTTP
	default:
		return "", fmt.Errorf("unsupported OCR provider %q", provider)
	}
	u, err := url.Parse(strings.TrimSpace(service.Endpoint))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("OCR provider %s has no valid configured HTTP endpoint", provider)
	}
	if len(image) == 0 || len(image) > 32<<20 {
		return "", fmt.Errorf("OCR image must be between 1 byte and 32 MiB")
	}
	input := map[string]any{"image": base64.StdEncoding.EncodeToString(image)}
	if provider == "paddleocr" {
		input = map[string]any{"file": base64.StdEncoding.EncodeToString(image), "fileType": 1, "visualize": false}
	}
	body, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("encode OCR request")
	}
	seconds := service.TimeoutSeconds
	if seconds <= 0 {
		seconds = 120
	}
	if seconds > 600 {
		seconds = 600
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("construct OCR request")
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range service.CustomHeaders {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "authorization", "content-type", "content-length", "host", "connection", "transfer-encoding", "cookie", "proxy-authorization":
			continue
		}
		req.Header.Set(key, value)
	}

	if service.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+service.APIKey)
	}
	client := &http.Client{Transport: safeTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("OCR request canceled or timed out: %w", ctx.Err())
		}
		return "", fmt.Errorf("OCR provider %s request failed", provider)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("OCR provider %s returned HTTP %d", provider, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return "", fmt.Errorf("read OCR response")
	}
	if len(raw) > maxResponseBytes {
		return "", fmt.Errorf("OCR response exceeds 8 MiB")
	}
	text, err := decodeResponse(provider, raw)
	if err == nil {
		if sink, ok := ctx.Value(layoutSinkKey{}).(func([]types.OCRTextRegion)); ok {
			sink(decodeLayout(provider, raw, image))
		}
	}
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "No text content.", nil
	}
	return text, nil
}
func decodeResponse(provider string, raw []byte) (string, error) {
	if provider == "http" {
		var result struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(raw, &result) != nil || result.Text == nil {
			return "", fmt.Errorf("OCR HTTP response must contain a text string")
		}
		return *result.Text, nil
	}
	var result struct {
		ErrorCode *int `json:"errorCode"`
		Result    struct {
			Results []struct {
				Pruned struct {
					Texts *[]string `json:"rec_texts"`
				} `json:"prunedResult"`
			} `json:"ocrResults"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &result) != nil || result.ErrorCode == nil {
		return "", fmt.Errorf("invalid PaddleOCR response envelope")
	}
	if *result.ErrorCode != 0 {
		return "", fmt.Errorf("PaddleOCR service returned error code %d", *result.ErrorCode)
	}
	if len(result.Result.Results) == 0 {
		return "", fmt.Errorf("PaddleOCR response is missing ocrResults")
	}
	var lines []string
	for _, page := range result.Result.Results {
		if page.Pruned.Texts == nil {
			return "", fmt.Errorf("PaddleOCR response is missing rec_texts")
		}
		lines = append(lines, (*page.Pruned.Texts)...)
	}
	return strings.Join(lines, "\n"), nil
}
