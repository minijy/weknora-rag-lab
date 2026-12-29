package handler

import (
	"errors"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"net/http"
	"strconv"
)

func reviewError(c *gin.Context, err error) {
	status := http.StatusInternalServerError
	message := "Review operation failed"
	switch {
	case errors.Is(err, service.ErrRAGReviewForbidden):
		status = http.StatusForbidden
		message = err.Error()
	case errors.Is(err, gorm.ErrRecordNotFound):
		status = http.StatusNotFound
		message = "Review or target message not found"
	case errors.Is(err, service.ErrRAGReviewConflict):
		status = http.StatusConflict
		message = err.Error()
	case errors.Is(err, service.ErrRAGReviewInvalid):
		status = http.StatusBadRequest
		message = err.Error()
	}
	c.JSON(status, gin.H{"success": false, "message": message})
}
func (h *AuditLogHandler) ListRAGReviews(c *gin.Context) {
	if h.ragReviews == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "25"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	rows, err := h.ragReviews.List(c.Request.Context(), c.DefaultQuery("status", "pending"), limit, offset)
	if err != nil {
		reviewError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": rows})
}
func (h *AuditLogHandler) GetRAGReview(c *gin.Context) {
	if h.ragReviews == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	row, err := h.ragReviews.Detail(c.Request.Context(), c.Param("review_id"))
	if err != nil {
		reviewError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": row})
}
func (h *AuditLogHandler) DecideRAGReview(c *gin.Context) {
	if h.ragReviews == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024*1024+8192)
	var decision types.RAGReviewDecision
	if err := c.ShouldBindJSON(&decision); err != nil {
		reviewError(c, service.ErrRAGReviewInvalid)
		return
	}
	row, err := h.ragReviews.Decide(c.Request.Context(), c.Param("review_id"), decision)
	if err != nil {
		reviewError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": row})
}
