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
		if hasTenant && (isGlobalUserSecurityRoute(c) || c.Query("scope") == "platform" || (!isGlobalAccountRoute(c) && !isTenantSelfRoute(c) && !isTenantUserManagementRoute(c) && !isTenantSettingsRoute(c) && !isTenantWalletRoute(c) && !isTenantCatalogRoute(c) && !isTenantRequestPluginRoute(c) && !isTenantDeploymentRoute(c) && !isTenantTokenRoute(c) && !isTenantRewardRoute(c) && !isTenantPaymentRoute(c) && !isTenantReportingRoute(c) && !isTenantTaskRoute(c) && !isTenantPlaygroundRoute(c) && c.FullPath() != "/api/notice" && c.FullPath() != "/api/status" && tenant != "default")) {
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
	if isTenantUserManagementRoute(c) || isTenantRequestPluginRoute(c) || isTenantTaskRoute(c) || (strings.HasPrefix(c.FullPath(), "/api/audit") && c.Query("tenant") != "") {
		return true
	}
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
	if strings.HasPrefix(path, "/api/system-task/") && path != "/api/system-task/log-cleanup" {
		return true
	}
	return strings.HasPrefix(path, "/api/user/topup") || strings.HasPrefix(path, "/api/user/stripe/") || strings.HasPrefix(path, "/api/user/creem/") || strings.HasPrefix(path, "/api/user/waffo/") || strings.HasPrefix(path, "/api/user/waffo-pancake/") || path == "/api/user/pay" || path == "/api/user/amount"
}

func isTenantCatalogRoute(c *gin.Context) bool {
	path := c.FullPath()
	for _, prefix := range []string{"/api/channel/", "/api/group/", "/api/prefill_group/", "/api/vendors/", "/api/models/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	switch path {
	case "/api/models",
		"/api/pricing",
		"/api/ratio_config",
		"/api/user/groups",
		"/api/user/self/groups",
		"/api/user/models",
		"/api/system-task/list",
		"/api/system-task/current",
		"/api/system-task/:task_id",
		"/api/system-task/history":
		return true
	default:
		return false
	}
}

func isTenantPlaygroundRoute(c *gin.Context) bool {
	return strings.HasPrefix(c.FullPath(), "/pg/")
}

func isTenantSelfRoute(c *gin.Context) bool {
	return c.FullPath() == "/api/user/self" && c.Request.Method == http.MethodGet
}

// Only the general options, pricing, and ratio sync endpoints have tenant-aware handlers.
func isTenantSettingsRoute(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/option/":
		return c.Request.Method == http.MethodGet || c.Request.Method == http.MethodPut
	case "/api/option/waffo-pancake/catalog",
		"/api/option/waffo-pancake/subscription-product-options":
		return c.Request.Method == http.MethodGet
	case "/api/option/waffo-pancake/pair",
		"/api/option/waffo-pancake/save",
		"/api/option/waffo-pancake/subscription-product":
		return c.Request.Method == http.MethodPost
	case "/api/option/model_pricing":
		return c.Request.Method == http.MethodGet || c.Request.Method == http.MethodPatch
	case "/api/option/model_pricing/issues", "/api/ratio_sync/channels":
		return c.Request.Method == http.MethodGet
	case "/api/option/model_pricing/convert",
		"/api/option/model_pricing/preview",
		"/api/option/rest_model_ratio",
		"/api/ratio_sync/fetch":
		return c.Request.Method == http.MethodPost
	default:
		return false
	}
}

func isTenantWalletRoute(c *gin.Context) bool {
	if strings.HasPrefix(c.FullPath(), "/api/subscription/admin/") {
		return true
	}
	switch c.FullPath() {
	case "/api/subscription/self", "/api/subscription/plans":
		return c.Request.Method == http.MethodGet
	case "/api/subscription/balance/pay":
		return c.Request.Method == http.MethodPost
	case "/api/subscription/self/preference":
		return c.Request.Method == http.MethodPut
	default:
		return false
	}
}

func isTenantRewardRoute(c *gin.Context) bool {
	path := c.FullPath()
	return strings.HasPrefix(path, "/api/redemption/") || path == "/api/user/checkin" || path == "/api/user/topup/info" ||
		(path == "/api/user/topup" && c.Request.Method == http.MethodPost)
}

func isTenantPaymentRoute(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/user/topup/self", "/api/user/topup":
		return c.Request.Method == http.MethodGet
	case "/api/user/topup/complete", "/api/user/pay", "/api/user/amount",
		"/api/user/stripe/pay", "/api/user/stripe/amount", "/api/user/creem/pay",
		"/api/user/waffo/pay", "/api/user/waffo/amount",
		"/api/user/waffo-pancake/pay", "/api/user/waffo-pancake/amount",
		"/api/subscription/epay/pay", "/api/subscription/stripe/pay",
		"/api/subscription/creem/pay", "/api/subscription/waffo-pancake/pay":
		return c.Request.Method == http.MethodPost
	default:
		return false
	}
}

func isTenantTokenRoute(c *gin.Context) bool {
	return strings.HasPrefix(c.FullPath(), "/api/token/")
}

func isTenantDeploymentRoute(c *gin.Context) bool {
	return strings.HasPrefix(c.FullPath(), "/api/deployments/")
}

// Only handlers that enforce object and field ownership may use tenant roles.
func isTenantUserManagementRoute(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/user/":
		return c.Request.Method == http.MethodGet || c.Request.Method == http.MethodPost || c.Request.Method == http.MethodPut
	case "/api/user/search", "/api/authz/catalog":
		return c.Request.Method == http.MethodGet
	case "/api/user/:id":
		return c.Request.Method == http.MethodGet || c.Request.Method == http.MethodDelete
	case "/api/user/manage":
		return c.Request.Method == http.MethodPost
	default:
		return false
	}
}

// Global identity and account-security operations never accept a tenant selector.
func isGlobalUserSecurityRoute(c *gin.Context) bool {
	switch c.FullPath() {
	case "/api/user/:id/oauth/bindings", "/api/user/:id/oauth/bindings/:provider_id", "/api/user/:id/bindings/:binding_type", "/api/user/:id/reset_passkey", "/api/user/:id/2fa", "/api/user/2fa/stats":
		return true
	default:
		return false
	}
}

// Tenant request processing can use installed plugins without managing their installation.
func isTenantRequestPluginRoute(c *gin.Context) bool {
	return strings.HasPrefix(c.FullPath(), "/api/request_plugin/") || (c.FullPath() == "/api/task_plugin_options" && c.Request.Method == http.MethodGet)
}

func isTenantReportingRoute(c *gin.Context) bool {
	path := c.FullPath()
	return strings.HasPrefix(path, "/api/log/") || strings.HasPrefix(path, "/api/data/") || strings.HasPrefix(path, "/api/audit") || strings.HasPrefix(path, "/api/perf-metrics") || path == "/api/rankings"
}

func isTenantTaskRoute(c *gin.Context) bool {
	path := c.FullPath()
	return strings.HasPrefix(path, "/api/task/") || path == "/api/task" || strings.HasPrefix(path, "/api/mj/")
}
