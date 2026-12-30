package providers

import "github.com/Tencent/WeKnora/internal/types"

func newPaddleOCRProvider() *Definition {
	return &Definition{ID: "paddleocr", Name: "PP-OCR (PaddleOCR)",
		Description:  "PaddleOCR general OCR HTTP service. Enter the full /ocr endpoint; not an OpenAI chat API.",
		Descriptions: map[string]string{"zh-CN": "PaddleOCR 通用文字识别服务。填写完整 /ocr 地址，不是 OpenAI 聊天接口。"},
		Icon:         genericIcon, Order: 80, Auth: AuthBearer, ModelTypes: []types.ModelType{types.ModelTypeOCR}, ExtraFields: []ExtraField{{Key: "timeout_seconds", Label: "Timeout (seconds)", Labels: map[string]string{"zh-CN": "超时（秒，1–600）"}, Type: "number", Default: "120"}}}
}
func newHTTPOCRProvider() *Definition {
	return &Definition{ID: "http", Name: "Compatible HTTP OCR",
		Description:  `POST {"image":"base64"} returns {"text":"recognized text"}. Enter the complete endpoint URL.`,
		Descriptions: map[string]string{"zh-CN": `兼容 OCR 接口：接收 {"image":"base64"}，返回 {"text":"识别文字"}。填写完整接口地址。`},
		Icon:         genericIcon, Order: 81, Auth: AuthBearer, ModelTypes: []types.ModelType{types.ModelTypeOCR}, ExtraFields: []ExtraField{{Key: "timeout_seconds", Label: "Timeout (seconds)", Labels: map[string]string{"zh-CN": "超时（秒，1–600）"}, Type: "number", Default: "120"}}}
}
