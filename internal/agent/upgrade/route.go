package upgrade

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// MountRoute attaches the release notification handler at POST /admin/upgrade.
func MountRoute(rg *gin.RouterGroup, w *Worker) {
	if w == nil {
		return
	}
	rg.POST("/admin/upgrade", upgradeHandler(w))
}

func upgradeHandler(w *Worker) gin.HandlerFunc {
	return func(c *gin.Context) {
		var hint struct {
			ReleaseID string `json:"release_id"`
			Force     bool   `json:"force"`
		}
		if err := c.ShouldBindJSON(&hint); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "send a JSON notification with a published release_id: " + err.Error()})
			return
		}

		result := w.applyReleaseHint(c.Request.Context(), hint.ReleaseID, hint.Force)
		code := result.Status.HTTPStatus()
		if result.Status == "invalid" {
			code = http.StatusBadRequest
		}
		c.JSON(code, result)
	}
}
