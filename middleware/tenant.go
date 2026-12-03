package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// RejectUnmigratedTenantRoutes prevents legacy handlers from accessing default
// tenant data when a caller selected another tenant.
func RejectUnmigratedTenantRoutes() gin.HandlerFunc {
	return func(c *gin.Context) {
		tenant, hasTenant := c.GetQuery("tenant")
		if hasTenant && (c.Query("scope") == "platform" || (!isGlobalAccountRoute(c) && !isTenantSelfRoute(c) && !isTenantSettingsRoute(c) && c.FullPath() != "/api/notice" && c.FullPath() != "/api/status" && tenant != "default")) {
			abortWithWebMessage(c, http.StatusForbidden, "TENANT_SCOPE_UNAVAILABLE", common.NewMessage("Tenant scope is unavailable"))
			return
		}
		c.Next()
	}
}

// TenantScope is an authorization decision for one explicit tenant.
type TenantScope struct {
	Tenant model.Tenant
	Role   int
	Group  string
}

func ResolveTenantScope(slug string, user *model.UserBase) (TenantScope, error) {
	var tenant model.Tenant
	if err := model.DB.Where("slug = ? AND status = ?", slug, common.UserStatusEnabled).First(&tenant).Error; err != nil {
		return TenantScope{}, err
	}
	if user.Role == common.RoleRootUser {
		return TenantScope{Tenant: tenant, Role: common.RoleRootUser, Group: user.Group}, nil
	}
	var membership model.TenantMembership
	if err := model.DB.Where("tenant_id = ? AND user_id = ? AND status = ?", tenant.ID, user.Id, common.UserStatusEnabled).First(&membership).Error; err != nil {
		return TenantScope{}, err
	}
	return TenantScope{Tenant: tenant, Role: membership.Role, Group: membership.Group}, nil
}

// Global account operations remain available independently of tenant membership.
func isGlobalAccountRoute(c *gin.Context) bool {
	path := c.FullPath()
	if strings.HasPrefix(path, "/api/tenants") || (path == "/api/user/self/tenants" || path == "/api/user/:id/tenants") || strings.HasPrefix(path, "/api/user/sessions") || strings.HasPrefix(path, "/api/user/access_tokens") || strings.HasPrefix(path, "/api/user/passkey") || strings.HasPrefix(path, "/api/user/2fa") || strings.HasPrefix(path, "/api/user/oauth") || strings.HasPrefix(path, "/api/oauth") || strings.HasPrefix(path, "/api/verify") {
		return true
	}
	return path == "/api/user/self" && c.Request.Method != http.MethodGet || path == "/api/user/setting"
}

// Legacy tenant-owned routes bind to the default tenant until migrated.
func requiresTenantScope(c *gin.Context) bool {
	path := c.FullPath()
	for _, prefix := range []string{"/api/channel/", "/api/token/", "/api/subscription/", "/api/redemption/", "/api/log/", "/api/data/", "/api/group/", "/api/prefill_group/", "/api/mj/", "/api/task/", "/api/vendors/", "/api/models/", "/api/deployments/", "/pg/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for _, exact := range []string{"/api/user/self", "/api/user/self/groups", "/api/user/models", "/api/user/aff", "/api/user/aff_transfer", "/api/user/checkin", "/api/models", "/api/pricing", "/api/rankings", "/api/ratio_config"} {
		if path == exact {
			return true
		}
	}
	return strings.HasPrefix(path, "/api/user/topup") || strings.HasPrefix(path, "/api/user/stripe/") || strings.HasPrefix(path, "/api/user/creem/") || strings.HasPrefix(path, "/api/user/waffo/") || strings.HasPrefix(path, "/api/user/waffo-pancake/") || path == "/api/user/pay" || path == "/api/user/amount"
}

func isTenantSelfRoute(c *gin.Context) bool {
	return c.FullPath() == "/api/user/self" && c.Request.Method == http.MethodGet
}

// Only the general options endpoint has tenant-aware handlers.
func isTenantSettingsRoute(c *gin.Context) bool {
	return c.FullPath() == "/api/option/" && (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodPut)
}
