package ocr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/utils"
)

func TestPaddleOCRProtocol(t *testing.T) {
	allowOCRLoopback(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer private-key" {
			t.Error("missing authentication")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["fileType"] != float64(1) || body["file"] != base64.StdEncoding.EncodeToString([]byte("image")) || body["visualize"] != false {
			t.Errorf("wrong request: %v", body)
		}
		fmt.Fprint(w, `{"errorCode":0,"result":{"ocrResults":[{"prunedResult":{"rec_texts":["第二章 设立","Article 7: £5.78"]}}]}}`)
	}))
	defer server.Close()
	got, err := Recognize(context.Background(), "paddleocr", []byte("image"), config.OCRConfig{PaddleOCR: config.OCRServiceConfig{Endpoint: server.URL, APIKey: "private-key"}})
	if err != nil || got != "第二章 设立\nArticle 7: £5.78" {
		t.Fatalf("got %q, %v", got, err)
	}
}
func TestOCRResponseContracts(t *testing.T) {
	for _, tt := range []struct {
		provider, body, want string
		bad                  bool
	}{
		{"http", `{"text":"原文 £5.78"}`, "原文 £5.78", false},
		{"http", `{}`, "", true}, {"http", `{"text":4}`, "", true},
		{"paddleocr", `{"errorCode":0,"result":{"ocrResults":[{"prunedResult":{"rec_texts":[]}}]}}`, "", false},
		{"paddleocr", `{"errorCode":500,"errorMsg":"private"}`, "", true},
		{"paddleocr", `{"errorCode":0,"result":{}}`, "", true},
		{"paddleocr", `{"errorCode":0,"result":{"ocrResults":[{}]}}`, "", true},
		{"paddleocr", `not json`, "", true},
	} {
		t.Run(tt.provider+tt.body, func(t *testing.T) {
			got, err := decodeResponse(tt.provider, []byte(tt.body))
			if (err != nil) != tt.bad || got != tt.want {
				t.Fatalf("got %q %v", got, err)
			}
		})
	}
}
func TestOCRFailureDoesNotExposeSecretsOrFollowRedirects(t *testing.T) {
	allowOCRLoopback(t)
	destinationCalled := false
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { destinationCalled = true }))
	defer destination.Close()
	for _, status := range []int{302, 401, 503} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", destination.URL)
			w.WriteHeader(status)
			fmt.Fprint(w, "private-key private document")
		}))
		_, err := Recognize(context.Background(), "http", []byte("image"), config.OCRConfig{HTTP: config.OCRServiceConfig{Endpoint: server.URL, APIKey: "private-key"}})
		server.Close()
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe error %v", err)
		}
	}
	if destinationCalled {
		t.Fatal("followed redirect")
	}
}
func TestOCRCancellationAndConfiguration(t *testing.T) {
	allowOCRLoopback(t)
	if _, err := Recognize(context.Background(), "paddleocr", []byte("image"), config.OCRConfig{}); err == nil {
		t.Fatal("unconfigured endpoint accepted")
	}
	if _, err := Recognize(context.Background(), "unknown", []byte("image"), config.OCRConfig{}); err == nil {
		t.Fatal("unknown provider accepted")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"text":""}`) }))
	defer server.Close()
	cfg := config.OCRConfig{HTTP: config.OCRServiceConfig{Endpoint: server.URL}}
	text, err := Recognize(context.Background(), "http", []byte("image"), cfg)
	if err != nil || text != "No text content." {
		t.Fatalf("empty result %q %v", text, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Recognize(ctx, "http", []byte("image"), cfg); err == nil {
		t.Fatal("canceled request accepted")
	}
}

func allowOCRLoopback(t *testing.T) {
	t.Helper()
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(func() { utils.ResetSSRFWhitelistForTest() })
}
