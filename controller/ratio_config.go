package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
)

func GetRatioConfig(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}

	if !ratio_setting.IsExposeRatioEnabled() {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("The ratio config API is not enabled"))
		return
	}

	if isDefault || tenantID <= 0 {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data":    billing_setting.GetPricingSyncData(map[string]any(ratio_setting.GetExposedData())),
		})
		return
	}

	values, err := model.TenantPricingSyncOptions(tenantID, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	data := map[string]any{
		"model_ratio":        values["ModelRatio"],
		"completion_ratio":   values["CompletionRatio"],
		"cache_ratio":        values["CacheRatio"],
		"create_cache_ratio": values["CreateCacheRatio"],
		"model_price":        values["ModelPrice"],
	}
	if modes := values["billing_setting.billing_mode"]; len(modes) > 0 {
		data[billing_setting.BillingModeField] = modes
	}
	if exprs := values["billing_setting.billing_expr"]; len(exprs) > 0 {
		data[billing_setting.BillingExprField] = exprs
	}
	if pluginExprs := values[billing_setting.PluginBillingExprOption]; len(pluginExprs) > 0 {
		data["plugin_billing_expr"] = pluginExprs
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
}
