package service

import (
	"maps"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
)

func requestGroupTenant(c *gin.Context) (int, bool) {
	if c == nil {
		return 0, true
	}
	if id := c.GetInt("tenant_id"); id > 0 {
		return id, c.GetString("tenant_slug") == "default"
	}
	return 0, true
}

func tenantGroupSettingsOrDefault(tenantID int, isDefault bool) *model.TenantGroupSettings {
	cfg, err := model.GetTenantGroupSettings(tenantID, isDefault)
	if err == nil && cfg != nil {
		return cfg
	}
	fallback, _ := model.GetTenantGroupSettings(0, true)
	return fallback
}

func GetUserUsableGroups(userGroup string) map[string]string {
	return GetUserUsableGroupsForTenant(0, true, userGroup)
}

func GetUserUsableGroupsForTenant(tenantID int, isDefault bool, userGroup string) map[string]string {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	groupsCopy := make(map[string]string, len(cfg.UserUsableGroups))
	maps.Copy(groupsCopy, cfg.UserUsableGroups)
	if userGroup != "" {
		if specialSettings, ok := cfg.GroupSpecialUsableGroup[userGroup]; ok {
			// 处理特殊可用分组
			for specialGroup, desc := range specialSettings {
				if after, ok := strings.CutPrefix(specialGroup, "-:"); ok {
					delete(groupsCopy, after)
				} else if after, ok := strings.CutPrefix(specialGroup, "+:"); ok {
					groupsCopy[after] = desc
				} else {
					groupsCopy[specialGroup] = desc
				}
			}
		}
		// 如果userGroup不在UserUsableGroups中，返回UserUsableGroups + userGroup。
		// 描述是英文源文本，由 web 控制台翻译；管理员配置的描述原样显示。
		if _, ok := groupsCopy[userGroup]; !ok {
			groupsCopy[userGroup] = "User group"
		}
	}
	return groupsCopy
}

func GroupInUserUsableGroups(userGroup, groupName string) bool {
	return GroupInUserUsableGroupsForTenant(0, true, userGroup, groupName)
}

func GroupInUserUsableGroupsForTenant(tenantID int, isDefault bool, userGroup, groupName string) bool {
	_, ok := GetUserUsableGroupsForTenant(tenantID, isDefault, userGroup)[groupName]
	return ok
}

func ContainsGroupRatioForTenant(tenantID int, isDefault bool, groupName string) bool {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	_, ok := cfg.GroupRatios[groupName]
	return ok
}

func GetGroupRatioCopyForTenant(tenantID int, isDefault bool) map[string]float64 {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	return maps.Clone(cfg.GroupRatios)
}

func IsUserSelectableGroup(userGroup, groupName string) bool {
	return IsUserSelectableGroupForTenant(0, true, userGroup, groupName)
}

func IsUserSelectableGroupForTenant(tenantID int, isDefault bool, userGroup, groupName string) bool {
	if groupName == "" || groupName == "auto" {
		return false
	}
	return GroupInUserUsableGroupsForTenant(tenantID, isDefault, userGroup, groupName) && ContainsGroupRatioForTenant(tenantID, isDefault, groupName)
}

func GetMaxTokenAutoGroupsForTenant(tenantID int, isDefault bool) int {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	if cfg.MaxTokenAutoGroups > 0 {
		return cfg.MaxTokenAutoGroups
	}
	return setting.DefaultMaxTokenAutoGroups
}

// GetUserAutoGroup 根据用户分组获取自动分组设置
func GetUserAutoGroup(userGroup string) []string {
	return GetUserAutoGroupForTenant(0, true, userGroup)
}

func GetUserAutoGroupForTenant(tenantID int, isDefault bool, userGroup string) []string {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	autoGroups := make([]string, 0)
	seen := make(map[string]struct{})
	for _, group := range cfg.AutoGroups {
		if !IsUserSelectableGroupForTenant(tenantID, isDefault, userGroup, group) {
			continue
		}
		if _, ok := seen[group]; ok {
			continue
		}
		seen[group] = struct{}{}
		autoGroups = append(autoGroups, group)
	}
	return autoGroups
}

// FilterUserTokenAutoGroups applies current permissions before the current
// per-token limit. It intentionally does not fall back to the global Auto list.
func FilterUserTokenAutoGroups(userGroup string, groups []string) []string {
	return FilterUserTokenAutoGroupsForTenant(0, true, userGroup, groups)
}

func FilterUserTokenAutoGroupsForTenant(tenantID int, isDefault bool, userGroup string, groups []string) []string {
	maxCount := GetMaxTokenAutoGroupsForTenant(tenantID, isDefault)
	filtered := make([]string, 0, min(len(groups), maxCount))
	seen := make(map[string]struct{})
	for _, group := range groups {
		if !IsUserSelectableGroupForTenant(tenantID, isDefault, userGroup, group) {
			continue
		}
		if _, ok := seen[group]; ok {
			continue
		}
		seen[group] = struct{}{}
		filtered = append(filtered, group)
		if len(filtered) == maxCount {
			break
		}
	}
	return filtered
}

// GetRequestAutoGroups resolves the ordered Auto groups for the current token.
// The absence of the context value means that the token inherits the complete
// global Auto list; a present (even empty) value is an explicit token snapshot.
func GetRequestAutoGroups(c *gin.Context, userGroup string) []string {
	tenantID, isDefault := requestGroupTenant(c)
	value, ok := common.GetContextKey(c, constant.ContextKeyTokenAutoGroups)
	if !ok {
		return GetUserAutoGroupForTenant(tenantID, isDefault, userGroup)
	}
	groups, ok := value.([]string)
	if !ok {
		return []string{}
	}
	return FilterUserTokenAutoGroupsForTenant(tenantID, isDefault, userGroup, groups)
}

// GetGroupsEnabledModels 按 groups 顺序获取各分组启用的模型并去重
func GetGroupsEnabledModels(groups []string) []string {
	tenantID, isDefault := model.ResolveTenantFilterTarget(model.DB, 0)
	return GetGroupsEnabledModelsForTenant(tenantID, isDefault, groups)
}

func GetGroupsEnabledModelsForTenant(tenantID int, isDefault bool, groups []string) []string {
	seen := make(map[string]struct{})
	models := make([]string, 0)
	for _, group := range groups {
		for _, modelName := range model.GetTenantGroupEnabledModels(tenantID, isDefault, group) {
			if _, ok := seen[modelName]; !ok {
				seen[modelName] = struct{}{}
				models = append(models, modelName)
			}
		}
	}
	return models
}

// GetUserGroupRatio 获取用户使用某个分组的倍率
// userGroup 用户分组
// group 需要获取倍率的分组
func GetUserGroupRatio(userGroup, group string) float64 {
	return GetUserGroupRatioForTenant(0, true, userGroup, group)
}

func GetUserGroupRatioForTenant(tenantID int, isDefault bool, userGroup, group string) float64 {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	if gp, ok := cfg.GroupGroupRatios[userGroup]; ok {
		if ratio, ok := gp[group]; ok {
			return ratio
		}
	}
	if ratio, ok := cfg.GroupRatios[group]; ok {
		return ratio
	}
	if isDefault || tenantID <= 0 {
		common.SysLog(common.LogText("group ratio not found: %s", group))
	}
	return 1
}

func GetUsableGroupDescriptionForTenant(tenantID int, isDefault bool, groupName string) string {
	cfg := tenantGroupSettingsOrDefault(tenantID, isDefault)
	if desc, ok := cfg.UserUsableGroups[groupName]; ok {
		return desc
	}
	return groupName
}
