package assets

import _ "embed"

//go:embed asr_test.wav
var ASRTestWAV []byte

// OCRTestPNG contains only a synthetic OCR connection probe, no user content.
//
//go:embed ocr_test.png
var OCRTestPNG []byte
