package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

func resolveCatalogTenant(c *gin.Context) (int, bool) {
	if c != nil {
		if raw, ok := c.Get("tenant_scope"); ok {
			scope := raw.(middleware.TenantScope)
			return scope.Tenant.ID, scope.Tenant.Slug == "default"
		}
	}
	return model.ResolveTenantFilterTarget(model.DB, 0)
}

func resolveEffectiveCatalogTenantID(c *gin.Context) int {
	tenantID, _ := resolveCatalogTenant(c)
	return tenantID
}

func resolveCatalogUserGroup(c *gin.Context) string {
	if c != nil {
		if raw, ok := c.Get("tenant_scope"); ok {
			scope := raw.(middleware.TenantScope)
			if scope.Group != "" {
				return scope.Group
			}
		}
	}
	if userID := c.GetInt("id"); userID > 0 {
		group, _ := model.GetUserGroup(userID, false)
		return group
	}
	return ""
}

func canInCurrentTenant(c *gin.Context, perm authz.Permission) bool {
	if c != nil {
		if raw, ok := c.Get("tenant_scope"); ok {
			scope := raw.(middleware.TenantScope)
			return authz.CanInTenant(scope.Tenant.ID, c.GetInt("id"), c.GetInt("role"), perm)
		}
	}
	return authz.Can(c.GetInt("id"), c.GetInt("role"), perm)
}

func resolvePublicTenant(c *gin.Context) (int, bool, error) {
	if c != nil {
		if raw, ok := c.Get("tenant_scope"); ok {
			scope := raw.(middleware.TenantScope)
			return scope.Tenant.ID, scope.Tenant.Slug == "default", nil
		}
		if slug, explicit := c.GetQuery("tenant"); explicit {
			var tenant model.Tenant
			if err := model.DB.Where("slug = ? AND status = ?", slug, common.UserStatusEnabled).First(&tenant).Error; err != nil {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
					"success": false,
					"code":    "TENANT_ACCESS_DENIED",
					"message": "Tenant access denied",
				})
				return 0, false, err
			}
			return tenant.ID, tenant.Slug == "default", nil
		}
	}
	tenantID, isDefault := model.ResolveTenantFilterTarget(model.DB, 0)
	return tenantID, isDefault, nil
}

func reportingTenant(c *gin.Context) model.TenantQueryScope {
	tenantID, isDefault := resolveCatalogTenant(c)
	if c.GetInt("tenant_id") > 0 {
		tenantID, isDefault = model.ResolveTenantFilterTarget(model.DB, c.GetInt("tenant_id"))
	}
	return model.TenantQueryScope{TenantID: tenantID, IsDefault: isDefault}
}
