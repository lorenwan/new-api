package controller

import (
	"net/http"
	"sort"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func GetGroups(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	groupSet := make(map[string]struct{})
	for groupName := range service.GetGroupRatioCopyForTenant(tenantID, isDefault) {
		groupSet[groupName] = struct{}{}
	}
	if channelGroups, err := model.GetTenantChannelGroups(tenantID, isDefault); err == nil {
		for _, groupName := range channelGroups {
			if groupName != "" {
				groupSet[groupName] = struct{}{}
			}
		}
	}
	groupNames := make([]string, 0, len(groupSet))
	for groupName := range groupSet {
		groupNames = append(groupNames, groupName)
	}
	sort.Strings(groupNames)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    groupNames,
	})
}

func GetUserGroups(c *gin.Context) {
	tenantID, isDefault, err := resolvePublicTenant(c)
	if err != nil {
		return
	}
	usableGroups := make(map[string]map[string]any)
	userGroup := resolveCatalogUserGroup(c)
	// /api/user/groups is public, so anonymous requests have no user id and use the public groups
	if userGroup == "" && isDefault {
		if userId := c.GetInt("id"); userId > 0 {
			userGroup, _ = model.GetUserGroup(userId, false)
		}
	}
	userUsableGroups := service.GetUserUsableGroupsForTenant(tenantID, isDefault, userGroup)
	for groupName := range service.GetGroupRatioCopyForTenant(tenantID, isDefault) {
		// UserUsableGroups contains the groups that the user can use
		if desc, ok := userUsableGroups[groupName]; ok {
			usableGroups[groupName] = map[string]any{
				"ratio": service.GetUserGroupRatioForTenant(tenantID, isDefault, userGroup, groupName),
				"desc":  desc,
			}
		}
	}
	if channelGroups, chErr := model.GetTenantChannelGroups(tenantID, isDefault); chErr == nil {
		for _, groupName := range channelGroups {
			if _, exists := usableGroups[groupName]; exists {
				continue
			}
			if desc, ok := userUsableGroups[groupName]; ok {
				usableGroups[groupName] = map[string]any{
					"ratio": service.GetUserGroupRatioForTenant(tenantID, isDefault, userGroup, groupName),
					"desc":  desc,
				}
			}
		}
	}
	if _, ok := userUsableGroups["auto"]; ok {
		usableGroups["auto"] = map[string]any{
			"ratio": "auto",
			"desc":  service.GetUsableGroupDescriptionForTenant(tenantID, isDefault, "auto"),
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    usableGroups,
	})
}
