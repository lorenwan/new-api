package controller

import (
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

// GetPrefillGroups 获取预填组列表，可通过 ?type=xxx 过滤
func GetPrefillGroups(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	groupType := c.Query("type")
	groups, err := model.GetAllPrefillGroupsForTenant(tenantID, isDefault, groupType)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, groups)
}

// CreatePrefillGroup 创建新的预填组
func CreatePrefillGroup(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	var g model.PrefillGroup
	if err := c.ShouldBindJSON(&g); err != nil {
		common.ApiError(c, err)
		return
	}
	if g.Name == "" || g.Type == "" {
		common.ApiErrorT(c, "Group name and type cannot be empty")
		return
	}
	// 创建前检查名称
	if dup, err := model.IsPrefillGroupNameDuplicatedForTenant(tenantID, isDefault, 0, g.Name); err != nil {
		common.ApiError(c, err)
		return
	} else if dup {
		common.ApiErrorT(c, "Group name already exists")
		return
	}

	g.TenantID = tenantID
	if err := g.Insert(); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, &g)
}

// UpdatePrefillGroup 更新预填组
func UpdatePrefillGroup(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	var g model.PrefillGroup
	if err := c.ShouldBindJSON(&g); err != nil {
		common.ApiError(c, err)
		return
	}
	if g.Id == 0 {
		common.ApiErrorT(c, "Missing group ID")
		return
	}
	saved, err := model.GetPrefillGroupByIDForTenant(tenantID, isDefault, g.Id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	g.TenantID = saved.TenantID
	// 名称冲突检查
	if dup, err := model.IsPrefillGroupNameDuplicatedForTenant(tenantID, isDefault, g.Id, g.Name); err != nil {
		common.ApiError(c, err)
		return
	} else if dup {
		common.ApiErrorT(c, "Group name already exists")
		return
	}

	if err := g.Update(); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, &g)
}

// DeletePrefillGroup 删除预填组
func DeletePrefillGroup(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := model.DeletePrefillGroupByIDForTenant(tenantID, isDefault, id); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}
