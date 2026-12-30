package handler

import (
	"net/http"

	"github.com/Tencent/WeKnora/internal/assets"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/models/ocr"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// CheckOCRModel probes the draft endpoint and response protocol, with a small
// synthetic image. A successful probe is not an OCR accuracy certification.
func (h *InitializationHandler) CheckOCRModel(c *gin.Context) {
	ctx := c.Request.Context()
	var req ModelTestRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError("invalid OCR test request"))
		return
	}
	req.ModelType = types.ModelTypeOCR
	if _, err := h.fillSecretsFromStoredModel(ctx, &req); err != nil {
		c.Error(err)
		return
	}
	model := h.buildTestModel(&req, types.ModelTypeOCR, types.ModelSourceRemote)
	if err := ocr.ValidateModel(model); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	_, err := ocr.RecognizeModel(ctx, model, assets.OCRTestPNG)
	message := "OCR service protocol test passed"
	if err != nil {
		message = err.Error()
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"available": err == nil, "message": message}})
}
