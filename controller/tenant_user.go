package controller

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type tenantUserView struct {
	ID               int                  `json:"id"`
	Username         string               `json:"username"`
	DisplayName      string               `json:"display_name"`
	Role             int                  `json:"role"`
	Status           int                  `json:"status"`
	Group            string               `json:"group"`
	Quota            int                  `json:"quota"`
	UsedQuota        int                  `json:"used_quota"`
	RequestCount     int                  `json:"request_count"`
	CreatedAt        int64                `json:"created_at"`
	LastLoginAt      int64                `json:"last_login_at"`
	AdminPermissions authz.PermissionsMap `json:"admin_permissions,omitempty" gorm:"-"`
}

func tenantUserQuery(tenantID int) *gorm.DB {
	return model.DB.Table("users").Joins("JOIN tenant_memberships ON tenant_memberships.user_id = users.id").Joins("LEFT JOIN tenant_user_accounts ON tenant_user_accounts.user_id = users.id AND tenant_user_accounts.tenant_id = tenant_memberships.tenant_id").Where("tenant_memberships.tenant_id = ? AND tenant_memberships.status <> ? AND users.deleted_at IS NULL", tenantID, model.TenantMembershipRemoved)
}

func tenantUserSelect(query *gorm.DB, scope middleware.TenantScope) *gorm.DB {
	group := model.DB.Statement.Quote("group")
	balances := "COALESCE(tenant_user_accounts.quota, 0) AS quota, COALESCE(tenant_user_accounts.used_quota, 0) AS used_quota, COALESCE(tenant_user_accounts.request_count, 0) AS request_count"
	if scope.Tenant.Slug == "default" {
		// The legacy wallet remains authoritative until tenant billing is migrated.
		balances = "users.quota, users.used_quota, users.request_count"
	}
	return query.Select("users.id, users.username, users.display_name, users.created_at, users.last_login_at, tenant_memberships.role, tenant_memberships.status, tenant_memberships." + group + " AS " + group + ", " + balances)
}

func listTenantUsers(c *gin.Context, scope middleware.TenantScope, search bool) {
	query := tenantUserQuery(scope.Tenant.ID)
	if search {
		keyword := c.Query("keyword")
		like := "%" + keyword + "%"
		if id, err := strconv.Atoi(keyword); err == nil {
			query = query.Where("(users.id = ? OR users.username LIKE ? OR users.email LIKE ? OR users.display_name LIKE ?)", id, like, like, like)
		} else {
			query = query.Where("(users.username LIKE ? OR users.email LIKE ? OR users.display_name LIKE ?)", like, like, like)
		}
		if group := c.Query("group"); group != "" {
			query = query.Where(clause.Eq{Column: clause.Column{Table: "tenant_memberships", Name: "group"}, Value: group})
		}
		for _, field := range []string{"role", "status"} {
			if value, err := strconv.Atoi(c.Query(field)); err == nil {
				query = query.Where(clause.Eq{Column: clause.Column{Table: "tenant_memberships", Name: field}, Value: value})
			}
		}
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	page := common.GetPageQuery(c)
	sort := model.NewUserSortOptions(c.Query("sort_by"), c.Query("sort_order"))
	table := "users"
	if sort.SortBy == "group" {
		table = "tenant_memberships"
	}
	if sort.SortBy == "quota" && scope.Tenant.Slug != "default" {
		table = "tenant_user_accounts"
	}
	query = tenantUserSelect(query, scope).Order(clause.OrderByColumn{Column: clause.Column{Table: table, Name: sort.SortBy}, Desc: sort.SortOrder != "asc"})
	if sort.SortBy != "id" {
		query = query.Order(clause.OrderByColumn{Column: clause.Column{Table: "users", Name: "id"}, Desc: true})
	}
	users := make([]tenantUserView, 0)
	if err := query.Offset(page.GetStartIdx()).Limit(page.GetPageSize()).Scan(&users).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	page.SetTotal(int(total))
	page.SetItems(users)
	common.ApiSuccess(c, page)
}

func getTenantUser(c *gin.Context, scope middleware.TenantScope, id int) {
	var user tenantUserView
	result := tenantUserSelect(tenantUserQuery(scope.Tenant.ID), scope).Where("users.id = ?", id).Scan(&user)
	if result.Error != nil {
		common.ApiError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		common.ApiError(c, gorm.ErrRecordNotFound)
		return
	}
	if !canManageTargetRole(scope.Role, user.Role) {
		common.ApiErrorT(c, "No permission to access users of same or higher level")
		return
	}
	user.AdminPermissions = authz.TenantCapabilities(scope.Tenant.ID, user.ID, user.Role)
	common.ApiSuccess(c, user)
}

func updateTenantUser(c *gin.Context, scope middleware.TenantScope) {
	var input struct {
		ID               int                        `json:"id"`
		Group            string                     `json:"group"`
		Password         string                     `json:"password"`
		AdminPermissions map[string]map[string]bool `json:"admin_permissions"`
	}
	if err := common.DecodeJson(c.Request.Body, &input); err != nil || input.ID <= 0 || input.Group == "" || len(input.Group) > 64 || input.Password != "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var membership model.TenantMembership
	if err := model.DB.Where("tenant_id = ? AND user_id = ? AND status <> ?", scope.Tenant.ID, input.ID, model.TenantMembershipRemoved).First(&membership).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if !canManageTargetRole(scope.Role, membership.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	if input.AdminPermissions != nil {
		if scope.Role != common.RoleRootUser || membership.Role != common.RoleAdminUser {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		if requireAdminUserProof(c, service.VerificationScopeAdminUserUpdate, map[string]any{"user_id": input.ID, "tenant_id": scope.Tenant.ID}) == nil {
			return
		}
	}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockTenantUserChange(tx, c, scope, membership); err != nil {
			return err
		}
		if err := tx.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ?", scope.Tenant.ID, input.ID).Update("group", input.Group).Error; err != nil {
			return err
		}
		if input.AdminPermissions != nil {
			return authz.SetTenantUserPermissionsInTx(tx, scope.Tenant.ID, input.ID, input.AdminPermissions)
		}
		return nil
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	if input.AdminPermissions != nil {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	recordManageAuditFor(c, input.ID, "user.update", map[string]any{"tenant_id": scope.Tenant.ID, "id": input.ID, "admin_permissions_updated": input.AdminPermissions != nil})
	common.ApiSuccess(c, nil)
}

func createTenantUser(c *gin.Context, scope middleware.TenantScope) {
	var input model.User
	if err := common.DecodeJson(c.Request.Body, &input); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	if input.Username == "" || input.Password == "" || !common.IsValidateRole(input.Role) || input.Role == common.RoleGuestUser || input.Role >= scope.Role {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.Struct(&input); err != nil {
		common.ApiErrorT(c, "Invalid input {{error}}", map[string]any{"error": err.Error()})
		return
	}
	if input.Group == "" {
		input.Group = "default"
	}
	if len(input.Group) > 64 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if input.DisplayName == "" {
		input.DisplayName = input.Username
	}
	if input.AdminPermissions != nil && (scope.Role != common.RoleRootUser || input.Role != common.RoleAdminUser) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if input.Role >= common.RoleAdminUser {
		if requireAdminUserProof(c, service.VerificationScopeAdminUserCreate, map[string]any{"role": input.Role, "tenant_id": scope.Tenant.ID}) == nil {
			return
		}
	}
	user := model.User{Username: input.Username, Password: input.Password, DisplayName: input.DisplayName, Role: common.RoleCommonUser}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockTenantActor(tx, c, scope); err != nil {
			return err
		}
		if err := user.InsertWithTx(tx, 0); err != nil {
			return err
		}
		if err := tx.Model(&model.TenantMembership{}).Where("user_id = ?", user.Id).Updates(map[string]any{"tenant_id": scope.Tenant.ID, "role": input.Role, "group": input.Group}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.TenantUserAccount{}).Where("user_id = ?", user.Id).Update("tenant_id", scope.Tenant.ID).Error; err != nil {
			return err
		}
		if scope.Tenant.Slug != "default" {
			if err := tx.Model(&model.User{}).Where("id = ?", user.Id).Update("quota", 0).Error; err != nil {
				return err
			}
		}
		if input.AdminPermissions != nil {
			return authz.SetTenantUserPermissionsInTx(tx, scope.Tenant.ID, user.Id, input.AdminPermissions)
		}
		return nil
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	if input.AdminPermissions != nil {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	user.FinishInsert(0)
	recordManageAuditFor(c, user.Id, "user.create", map[string]any{"tenant_id": scope.Tenant.ID, "username": user.Username, "role": input.Role})
	common.ApiSuccess(c, nil)
}

func manageTenantUser(c *gin.Context, scope middleware.TenantScope, input ManageRequest) {
	if input.Id <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if input.Action == "add_quota" {
		// The legacy wallet stays authoritative for the default tenant until
		// tenant billing is migrated; other tenants get theirs in ticket 06.
		if scope.Tenant.Slug != "default" {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		manageUserQuota(c, input)
		return
	}
	if input.Action == "delete" {
		removeTenantUser(c, scope, input.Id)
		return
	}
	var member model.TenantMembership
	if err := model.DB.Where("tenant_id = ? AND user_id = ? AND status <> ?", scope.Tenant.ID, input.Id, model.TenantMembershipRemoved).First(&member).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if !canManageTargetRole(scope.Role, member.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	updates := map[string]any{}
	switch input.Action {
	case "disable":
		if member.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot disable super administrator user")
			return
		}
		updates["status"] = common.UserStatusDisabled
	case "enable":
		updates["status"] = common.UserStatusEnabled
	case "promote":
		if scope.Role != common.RoleRootUser || member.Role >= common.RoleAdminUser {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		updates["role"] = common.RoleAdminUser
	case "demote":
		if scope.Role != common.RoleRootUser || member.Role != common.RoleAdminUser {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		updates["role"] = common.RoleCommonUser
	default:
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserManage, map[string]any{"user_id": input.Id, "action": input.Action, "tenant_id": scope.Tenant.ID})
	if authorization == nil {
		return
	}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockTenantUserChange(tx, c, scope, member); err != nil {
			return err
		}
		if err := tx.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ? AND role = ? AND status = ?", scope.Tenant.ID, input.Id, member.Role, member.Status).Updates(updates).Error; err != nil {
			return err
		}
		if input.Action == "demote" {
			return authz.ClearTenantUserPermissionsInTx(tx, scope.Tenant.ID, input.Id)
		}
		return nil
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	if input.Action == "demote" {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	recordManageAuditFor(c, input.Id, "user.manage", map[string]any{"tenant_id": scope.Tenant.ID, "id": input.Id, "action": input.Action, "verification_method": authorization.Method})
	common.ApiSuccess(c, nil)
}

func lockTenantActor(tx *gorm.DB, c *gin.Context, scope middleware.TenantScope) error {
	if c.GetInt("platform_role") == common.RoleRootUser {
		return nil
	}
	query := tx.Where("tenant_id = ? AND user_id = ? AND role = ? AND status = ?", scope.Tenant.ID, c.GetInt("id"), scope.Role, common.UserStatusEnabled)
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var actor model.TenantMembership
	return query.First(&actor).Error
}

func lockTenantUserChange(tx *gorm.DB, c *gin.Context, scope middleware.TenantScope, original model.TenantMembership) error {
	if err := lockTenantActor(tx, c, scope); err != nil {
		return err
	}
	query := tx.Where("tenant_id = ? AND user_id = ?", scope.Tenant.ID, original.UserID)
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var current model.TenantMembership
	if err := query.First(&current).Error; err != nil {
		return err
	}
	if current.Role != original.Role || current.Status != original.Status || !canManageTargetRole(scope.Role, current.Role) {
		return fmt.Errorf("tenant membership changed")
	}
	return nil
}

func removeTenantUser(c *gin.Context, scope middleware.TenantScope, userID int) {
	var member model.TenantMembership
	if err := model.DB.Where("tenant_id = ? AND user_id = ? AND status <> ?", scope.Tenant.ID, userID, model.TenantMembershipRemoved).First(&member).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	if member.Role == common.RoleRootUser || !canManageTargetRole(scope.Role, member.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, map[string]any{"user_id": userID, "tenant_id": scope.Tenant.ID})
	if authorization == nil {
		return
	}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockTenantUserChange(tx, c, scope, member); err != nil {
			return err
		}
		if err := model.RemoveTenantMemberWithTx(tx, scope.Tenant.ID, userID); err != nil {
			return err
		}
		return authz.ClearTenantUserPermissionsInTx(tx, scope.Tenant.ID, userID)
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	model.BumpSyncTopic(model.SyncTopicAuthz)
	if err := authz.ReloadPolicy(); err != nil {
		common.ApiError(c, err)
		return
	}
	recordManageAuditFor(c, userID, "user.delete", map[string]any{"tenant_id": scope.Tenant.ID, "id": userID, "verification_method": authorization.Method})
	common.ApiSuccess(c, nil)
}
