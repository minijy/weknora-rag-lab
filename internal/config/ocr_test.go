package config

import "testing"

func TestOCRConfigEnvironmentOverrides(t *testing.T) {
	t.Setenv("WEKNORA_OCR_PADDLEOCR_ENDPOINT", "http://ocr:8080/ocr")
	t.Setenv("WEKNORA_OCR_PADDLEOCR_API_KEY", "secret")
	t.Setenv("WEKNORA_OCR_PADDLEOCR_TIMEOUT_SECONDS", "45")
	c := Config{}
	applyOCREnvOverrides(&c)
	if c.OCR.PaddleOCR.Endpoint != "http://ocr:8080/ocr" || c.OCR.PaddleOCR.APIKey != "secret" || c.OCR.PaddleOCR.TimeoutSeconds != 45 {
		t.Fatal("OCR environment overrides were lost")
	}
}
