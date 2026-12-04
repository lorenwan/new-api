package controller

import (
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
)

func paymentReturnPath(suffix string) string {
	base := strings.TrimRight(system_setting.ServerAddress, "/")
	return base + suffix
}

func tenantPaymentReturnPath(c *gin.Context, suffix string) string {
	target := paymentReturnPath(suffix)
	if c == nil {
		return target
	}
	raw, ok := c.Get("tenant_scope")
	if !ok {
		return target
	}
	scope, ok := raw.(middleware.TenantScope)
	if !ok || scope.Tenant.Slug == "" || scope.Tenant.Slug == "default" {
		return target
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + "tenant=" + url.QueryEscape(scope.Tenant.Slug)
}

func tenantPaymentReturnPathByTenantID(tenantID int, suffix string) string {
	target := paymentReturnPath(suffix)
	if tenantID <= 0 || model.DB == nil {
		return target
	}
	var tenant model.Tenant
	if err := model.DB.Select("slug").Where("id = ?", tenantID).First(&tenant).Error; err != nil {
		return target
	}
	if tenant.Slug == "" || tenant.Slug == "default" {
		return target
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + "tenant=" + url.QueryEscape(tenant.Slug)
}
