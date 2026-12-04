package controller

import (
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
)

func filterPricingByUsableGroups(pricing []model.Pricing, usableGroup map[string]string) []model.Pricing {
	if len(pricing) == 0 {
		return pricing
	}
	if len(usableGroup) == 0 {
		return []model.Pricing{}
	}

	filtered := make([]model.Pricing, 0, len(pricing))
	for _, item := range pricing {
		// The pricing cache is shared by all viewers.
		groups := make([]string, 0, len(item.EnableGroup))
		for _, group := range item.EnableGroup {
			if _, ok := usableGroup[group]; ok || group == "all" {
				groups = append(groups, group)
			}
		}
		if len(groups) > 0 {
			item.EnableGroup = groups
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func resolvePublicUserGroup(c *gin.Context, tenantID int, isDefault bool) string {
	if isDefault {
		return common.GetContextKeyString(c, constant.ContextKeyUserGroup)
	}
	if raw, ok := c.Get("tenant_scope"); ok {
		scope := raw.(middleware.TenantScope)
		return scope.Group
	}
	if userID := c.GetInt("id"); userID > 0 && model.DB != nil {
		var membership model.TenantMembership
		if err := model.DB.Where("tenant_id = ? AND user_id = ? AND status = ?", tenantID, userID, common.UserStatusEnabled).First(&membership).Error; err == nil {
			return membership.Group
		}
	}
	return ""
}

func GetPricing(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	userGroup := resolvePublicUserGroup(c, tenantID, isDefault)
	usableGroup := service.GetUserUsableGroupsForTenant(tenantID, isDefault, userGroup)
	pricing := filterPricingByUsableGroups(model.GetPricingForTenant(tenantID, isDefault), usableGroup)
	groupRatio := service.GetGroupRatioCopyForTenant(tenantID, isDefault)
	groupSettings, settingsErr := model.GetTenantGroupSettings(tenantID, isDefault)
	for group := range groupRatio {
		if _, ok := usableGroup[group]; !ok {
			delete(groupRatio, group)
			continue
		}
		if userGroup != "" && settingsErr == nil && groupSettings != nil {
			if ratio, ok := groupSettings.GroupGroupRatios[userGroup][group]; ok {
				groupRatio[group] = ratio
			}
		}
	}

	c.JSON(200, gin.H{
		"success":            true,
		"data":               pricing,
		"vendors":            model.GetVendorsForTenant(tenantID, isDefault),
		"group_ratio":        groupRatio,
		"usable_group":       usableGroup,
		"supported_endpoint": model.GetSupportedEndpointMapForTenant(tenantID, isDefault),
		"auto_groups":        service.GetUserAutoGroupForTenant(tenantID, isDefault, userGroup),
		"model_order":        service.BuildModelSquareOrder(pricing, model.TenantQueryScope{TenantID: tenantID, IsDefault: isDefault}),
		"pricing_version":    "a42d372ccf0b5dd13ecf71203521f9d2",
	})
}

type modelSquareUsage struct {
	ModelName  string `json:"model_name"`
	Icon       string `json:"icon,omitempty"`
	VendorName string `json:"vendor_name,omitempty"`
	VendorIcon string `json:"vendor_icon,omitempty"`
	Requests   int64  `json:"requests"`
	Tokens     int64  `json:"tokens"`
}

// GetModelSquareUsage lists every model of the model square, whichever group
// can see it, with its usage for the order preview.
func GetModelSquareUsage(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	days := c.DefaultQuery("days", "7")
	if err := operation_setting.ValidateModelSquareOption("model_square_setting.sort_days", days); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	dayCount, _ := strconv.Atoi(days)
	totals, err := service.GetModelUsageTotals(dayCount, reportingTenant(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	usage := make(map[string]model.ModelUsageTotal, len(totals))
	for _, total := range totals {
		usage[total.ModelName] = total
	}
	if !isDefault {
		models, _, err := model.SearchModelsWithChannelsForTenant(tenantID, isDefault, "", "", "", "", 0, -1)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		vendorList, err := model.GetAllVendorsForTenant(tenantID, isDefault, 0, -1)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		vendors := make(map[int]*model.Vendor, len(vendorList))
		for _, v := range vendorList {
			vendors[v.Id] = v
		}
		rows := make([]modelSquareUsage, 0, len(models))
		for _, item := range models {
			var vendorName, vendorIcon string
			if v := vendors[item.VendorID]; v != nil {
				vendorName = v.Name
				vendorIcon = v.Icon
			}
			rows = append(rows, modelSquareUsage{
				ModelName:  item.ModelName,
				Icon:       item.Icon,
				VendorName: vendorName,
				VendorIcon: vendorIcon,
				Requests:   usage[item.ModelName].Requests,
				Tokens:     usage[item.ModelName].Tokens,
			})
		}
		common.ApiSuccess(c, rows)
		return
	}
	pricing := model.GetPricing()
	vendors := make(map[int]model.PricingVendor)
	for _, vendor := range model.GetVendors() {
		vendors[vendor.ID] = vendor
	}
	rows := make([]modelSquareUsage, 0, len(pricing))
	for _, item := range pricing {
		vendor := vendors[item.VendorID]
		total := usage[item.ModelName]
		rows = append(rows, modelSquareUsage{
			ModelName:  item.ModelName,
			Icon:       item.Icon,
			VendorName: vendor.Name,
			VendorIcon: vendor.Icon,
			Requests:   total.Requests,
			Tokens:     total.Tokens,
		})
	}
	common.ApiSuccess(c, rows)
}

func ResetModelRatio(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	if err := model.ResetModelRatioForTenant(tenantID, isDefault); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccessT(c, "Model ratios reset", nil)
}
