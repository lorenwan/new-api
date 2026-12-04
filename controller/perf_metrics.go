package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func usablePerfMetricGroups(c *gin.Context) []string {
	userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return []string{}
	}
	usableGroups := service.GetUserUsableGroupsForTenant(tenantID, isDefault, userGroup)
	settings, err := model.GetTenantGroupSettings(tenantID, isDefault)
	if err != nil {
		return []string{}
	}
	// A non-nil empty list restricts the metrics query to zero groups.
	groups := make([]string, 0, len(usableGroups))
	for group := range usableGroups {
		if _, configured := settings.GroupRatios[group]; group == "auto" || configured {
			groups = append(groups, group)
		}
	}
	return groups
}

func GetPerfMetricsSummary(c *gin.Context) {
	getPerfMetricsSummary(c, usablePerfMetricGroups(c))
}

func GetDashboardPerfMetricsSummary(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	settings, err := model.GetTenantGroupSettings(tenantID, isDefault)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	groups := []string{"auto"}
	for group := range settings.GroupRatios {
		groups = append(groups, group)
	}
	getPerfMetricsSummary(c, groups)
}

func getPerfMetricsSummary(c *gin.Context, groups []string) {
	if c.IsAborted() {
		return
	}
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	hours := 24
	if rawHours := c.Query("hours"); rawHours != "" {
		if parsed, err := strconv.Atoi(rawHours); err == nil {
			hours = parsed
		}
	}

	recentModels := c.QueryArray("recent_model")
	if len(recentModels) > perfmetrics.MaxRecentModels {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	result, err := perfmetrics.QuerySummaryAllForTenant(model.TenantQueryScope{TenantID: tenantID, IsDefault: isDefault}, hours, groups, recentModels...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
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

func GetPerfMetrics(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	modelName := c.Query("model")
	if modelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "model is required",
		})
		return
	}

	hours := 24
	if rawHours := c.Query("hours"); rawHours != "" {
		if parsed, err := strconv.Atoi(rawHours); err == nil {
			hours = parsed
		}
	}

	result, err := perfmetrics.Query(perfmetrics.QueryParams{
		Tenant:        model.TenantQueryScope{TenantID: tenantID, IsDefault: isDefault},
		Model:         modelName,
		Group:         c.Query("group"),
		Hours:         hours,
		AllowedGroups: usablePerfMetricGroups(c),
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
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
