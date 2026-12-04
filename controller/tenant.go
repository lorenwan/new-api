package controller

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var tenantSlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func CreateTenant(c *gin.Context) {
	var input struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Slug) > 64 || !tenantSlugPattern.MatchString(input.Slug) || input.Name == "" || len(input.Name) > 255 {
		common.ApiErrorT(c, "Invalid tenant name or slug")
		return
	}
	tenant := model.Tenant{Slug: input.Slug, Name: input.Name, Status: common.UserStatusEnabled}
	if err := model.DB.Create(&tenant).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, tenant)
}

func ListTenants(c *gin.Context) {
	page := common.GetPageQuery(c)
	var total int64
	if err := model.DB.Model(&model.Tenant{}).Count(&total).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	var tenants []model.Tenant
	if err := model.DB.Order("id").Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Find(&tenants).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	page.SetTotal(int(total))
	page.SetItems(tenants)
	common.ApiSuccess(c, page)
}

func GetTenant(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid tenant ID")
		return
	}
	var tenant model.Tenant
	if err := model.DB.First(&tenant, id).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, tenant)
}

type tenantSummaryResponse struct {
	MemberCount         int64  `json:"member_count"`
	ActiveMemberCount   int64  `json:"active_member_count"`
	ChannelCount        int64  `json:"channel_count"`
	EnabledChannelCount int64  `json:"enabled_channel_count"`
	ActiveTokenCount    int64  `json:"active_token_count"`
	TotalQuota          int64  `json:"total_quota"`
	TotalUsedQuota      int64  `json:"total_used_quota"`
	Notice              string `json:"notice"`
}

func GetTenantSummary(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid tenant ID")
		return
	}
	var tenant model.Tenant
	if err := model.DB.First(&tenant, id).Error; err != nil {
		common.ApiError(c, err)
		return
	}

	var summary tenantSummaryResponse
	if err := model.DB.Model(&model.TenantMembership{}).Where("tenant_id = ? AND status != ?", tenant.ID, model.TenantMembershipRemoved).Count(&summary.MemberCount).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := model.DB.Model(&model.TenantMembership{}).Where("tenant_id = ? AND status = ?", tenant.ID, common.UserStatusEnabled).Count(&summary.ActiveMemberCount).Error; err != nil {
		common.ApiError(c, err)
		return
	}

	isDefault := tenant.Slug == "default"
	channelQuery := model.DB.Model(&model.Channel{})
	tokenQuery := model.DB.Model(&model.Token{})
	if isDefault {
		channelQuery = channelQuery.Where("tenant_id IN (?, ?)", 0, tenant.ID)
		tokenQuery = tokenQuery.Where("tenant_id IN (?, ?)", 0, tenant.ID)
	} else {
		channelQuery = channelQuery.Where("tenant_id = ?", tenant.ID)
		tokenQuery = tokenQuery.Where("tenant_id = ?", tenant.ID)
	}
	if err := channelQuery.Count(&summary.ChannelCount).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := channelQuery.Where("status = ?", common.ChannelStatusEnabled).Count(&summary.EnabledChannelCount).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if err := tokenQuery.Where("status = ?", common.TokenStatusEnabled).Count(&summary.ActiveTokenCount).Error; err != nil {
		common.ApiError(c, err)
		return
	}

	var quotaSums struct {
		TotalQuota     int64
		TotalUsedQuota int64
	}
	if isDefault {
		if err := model.DB.Model(&model.User{}).Select("COALESCE(SUM(quota), 0) AS total_quota, COALESCE(SUM(used_quota), 0) AS total_used_quota").Scan(&quotaSums).Error; err != nil {
			common.ApiError(c, err)
			return
		}
	} else {
		if err := model.DB.Model(&model.TenantUserAccount{}).Where("tenant_id = ?", tenant.ID).Select("COALESCE(SUM(quota), 0) AS total_quota, COALESCE(SUM(used_quota), 0) AS total_used_quota").Scan(&quotaSums).Error; err != nil {
			common.ApiError(c, err)
			return
		}
	}
	summary.TotalQuota = quotaSums.TotalQuota
	summary.TotalUsedQuota = quotaSums.TotalUsedQuota

	if isDefault {
		common.OptionMapRWMutex.RLock()
		summary.Notice = common.OptionMap["Notice"]
		common.OptionMapRWMutex.RUnlock()
	} else if values, err := model.TenantOptions(tenant.ID); err == nil {
		summary.Notice = values["Notice"]
	}

	common.ApiSuccess(c, summary)
}

func ListUserTenants(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid user ID")
		return
	}
	var user model.User
	if err := model.DB.Select("id").First(&user, id).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	memberships := make([]model.TenantMembership, 0)
	if err := model.DB.Where("user_id = ?", id).Order("tenant_id").Find(&memberships).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, memberships)
}

func UpdateTenant(c *gin.Context) {
	var input struct {
		Name   *string `json:"name"`
		Status *int    `json:"status"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		common.ApiErrorT(c, "Invalid tenant ID")
		return
	}
	updates := make(map[string]any)
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" || len(name) > 255 {
			common.ApiErrorT(c, "Invalid tenant name or slug")
			return
		}
		updates["name"] = name
	}
	if input.Status != nil {
		if *input.Status != common.UserStatusEnabled && *input.Status != common.UserStatusDisabled {
			common.ApiErrorT(c, "Invalid tenant status")
			return
		}
		updates["status"] = *input.Status
	}
	if len(updates) > 0 {
		if err := model.DB.Model(&model.Tenant{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			common.ApiError(c, err)
			return
		}
	}
	var tenant model.Tenant
	if err := model.DB.First(&tenant, id).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, tenant)
}

func AssignTenantUser(c *gin.Context) {
	tenantID, err := strconv.Atoi(c.Param("id"))
	if err != nil || tenantID <= 0 {
		common.ApiErrorT(c, "Invalid tenant ID")
		return
	}
	userID, err := strconv.Atoi(c.Param("user_id"))
	if err != nil || userID <= 0 {
		common.ApiErrorT(c, "Invalid user ID")
		return
	}
	var input struct {
		Role   int    `json:"role"`
		Group  string `json:"group"`
		Status int    `json:"status"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}
	if !common.IsValidateRole(input.Role) || input.Role == common.RoleGuestUser || strings.TrimSpace(input.Group) == "" || len(input.Group) > 64 || (input.Status != common.UserStatusEnabled && input.Status != common.UserStatusDisabled) {
		common.ApiErrorT(c, "Invalid tenant membership")
		return
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		var tenant model.Tenant
		if err := tx.First(&tenant, tenantID).Error; err != nil {
			return err
		}
		var user model.User
		if err := tx.First(&user, userID).Error; err != nil {
			return err
		}
		membership := model.TenantMembership{TenantID: tenantID, UserID: userID, Role: input.Role, Group: input.Group, Status: input.Status}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}, {Name: "user_id"}}, DoUpdates: clause.AssignmentColumns([]string{"role", "group", "status", "updated_at"})}).Create(&membership).Error; err != nil {
			return err
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.TenantUserAccount{TenantID: tenantID, UserID: userID}).Error
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func RemoveTenantUser(c *gin.Context) {
	tenantID, err := strconv.Atoi(c.Param("id"))
	if err != nil || tenantID <= 0 {
		common.ApiErrorT(c, "Invalid tenant ID")
		return
	}
	userID, err := strconv.Atoi(c.Param("user_id"))
	if err != nil || userID <= 0 {
		common.ApiErrorT(c, "Invalid user ID")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, struct {
		UserID   int `json:"user_id"`
		TenantID int `json:"tenant_id"`
	}{UserID: userID, TenantID: tenantID})
	if authorization == nil {
		return
	}
	err = model.DB.Transaction(func(tx *gorm.DB) error {
		if err := model.RemoveTenantMemberWithTx(tx, tenantID, userID); err != nil {
			return err
		}
		return authz.ClearTenantUserPermissionsInTx(tx, tenantID, userID)
	})
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := authz.ReloadPolicy(); err != nil {
		common.SysError(common.LogText("failed to reload tenant permissions: %s", err.Error()))
	}
	recordManageAuditFor(c, userID, "tenant.membership_remove", map[string]any{
		"tenant_id": tenantID, "verification_method": authorization.Method,
	})
	common.ApiSuccess(c, nil)
}

func ListSelfTenants(c *gin.Context) {
	type tenantView struct {
		model.Tenant
		Role      int  `json:"role"`
		IsDefault bool `json:"is_default"`
	}
	var rows []struct {
		model.Tenant
		Role int
	}
	if c.GetInt("role") == common.RoleRootUser {
		var tenants []model.Tenant
		if err := model.DB.Where("status = ?", common.UserStatusEnabled).Order("id").Find(&tenants).Error; err != nil {
			common.ApiError(c, err)
			return
		}
		views := make([]tenantView, 0, len(tenants))
		for _, tenant := range tenants {
			views = append(views, tenantView{Tenant: tenant, Role: common.RoleRootUser, IsDefault: tenant.Slug == "default"})
		}
		common.ApiSuccess(c, views)
		return
	}
	if err := model.DB.Table("tenants").Select("tenants.*, tenant_memberships.role").Joins("JOIN tenant_memberships ON tenant_memberships.tenant_id = tenants.id").Where("tenant_memberships.user_id = ? AND tenant_memberships.status = ? AND tenants.status = ?", c.GetInt("id"), common.UserStatusEnabled, common.UserStatusEnabled).Order("tenants.id").Scan(&rows).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	views := make([]tenantView, 0, len(rows))
	for _, row := range rows {
		views = append(views, tenantView{Tenant: row.Tenant, Role: row.Role, IsDefault: row.Slug == "default"})
	}
	common.ApiSuccess(c, views)
}
