package config

import (
	"os"
	"strconv"
)

// OCRConfig holds administrator-owned endpoints, never upload-supplied URLs.
// Endpoints are full URLs (including /ocr), and API keys never enter task payloads.
type OCRConfig struct {
	PaddleOCR OCRServiceConfig `yaml:"paddleocr" json:"-"`
	HTTP      OCRServiceConfig `yaml:"http" json:"-"`
}
type OCRServiceConfig struct {
	CustomHeaders  map[string]string `yaml:"-" json:"-"`
	Endpoint       string            `yaml:"endpoint" json:"-"`
	APIKey         string            `yaml:"api_key" json:"-"`
	TimeoutSeconds int               `yaml:"timeout_seconds" json:"-"`
}

func applyOCREnvOverrides(cfg *Config) {
	for prefix, target := range map[string]*OCRServiceConfig{"WEKNORA_OCR_PADDLEOCR": &cfg.OCR.PaddleOCR, "WEKNORA_OCR_HTTP": &cfg.OCR.HTTP} {
		if v, ok := os.LookupEnv(prefix + "_ENDPOINT"); ok {
			target.Endpoint = v
		}
		if v, ok := os.LookupEnv(prefix + "_API_KEY"); ok {
			target.APIKey = v
		}
		if v := os.Getenv(prefix + "_TIMEOUT_SECONDS"); v != "" {
			if n, e := strconv.Atoi(v); e == nil {
				target.TimeoutSeconds = n
			}
		}
	}
}
