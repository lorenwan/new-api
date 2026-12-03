package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetRankings(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	result, err := service.GetRankingsSnapshot(c.DefaultQuery("period", "week"), model.TenantQueryScope{TenantID: tenantID, IsDefault: isDefault})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    result,
	})
}
