package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOCRModelDraftConnection(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	for _, provider := range []string{"paddleocr", "http"} {
		for _, valid := range []bool{true, false} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "Bearer test-secret", r.Header.Get("Authorization"))
				var input map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&input))
				key := "image"
				if provider == "paddleocr" {
					key = "file"
				}
				data, err := base64.StdEncoding.DecodeString(input[key].(string))
				require.NoError(t, err)
				_, err = png.Decode(bytes.NewReader(data))
				require.NoError(t, err)
				if !valid {
					w.Write([]byte(`{"unexpected":true}`))
					return
				}
				if provider == "http" {
					w.Write([]byte(`{"text":"OCR 123"}`))
				} else {
					w.Write([]byte(`{"errorCode":0,"result":{"ocrResults":[{"prunedResult":{"rec_texts":["OCR 123"]}}]}}`))
				}
			}))
			payload, _ := json.Marshal(map[string]string{"modelName": "test OCR", "baseUrl": srv.URL, "provider": provider, "apiKey": "test-secret"})
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/initialization/ocr/check", bytes.NewReader(payload))
			c.Request.Header.Set("Content-Type", "application/json")
			(&InitializationHandler{}).CheckOCRModel(c)
			require.Empty(t, c.Errors)
			var response struct {
				Data struct {
					Available bool `json:"available"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
			require.Equal(t, valid, response.Data.Available)
			require.NotContains(t, rec.Body.String(), "test-secret")
			srv.Close()
		}
	}
}
