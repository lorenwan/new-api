package model

import (
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

func IsChannelEnabledForGroupModel(group string, modelName string, channelID int) bool {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return IsChannelEnabledForGroupModelForTenant(tenantID, isDefault, group, modelName, channelID)
}

func IsChannelEnabledForGroupModelForTenant(tenantID int, isDefault bool, group string, modelName string, channelID int) bool {
	if group == "" || modelName == "" || channelID <= 0 {
		return false
	}
	if !common.MemoryCacheEnabled {
		return isChannelEnabledForGroupModelDB(tenantID, isDefault, group, modelName, channelID)
	}

	channelSyncLock.RLock()
	defer channelSyncLock.RUnlock()

	bucket := tenantBucketLocked(tenantID, isDefault)
	if bucket == nil {
		return false
	}

	if isChannelIDInList(bucket[group][modelName], channelID) {
		return true
	}
	normalized := ratio_setting.RoutingMatchModelName(modelName)
	if normalized != "" && normalized != modelName {
		return isChannelIDInList(bucket[group][normalized], channelID)
	}
	return false
}

func IsChannelEnabledForAnyGroupModel(groups []string, modelName string, channelID int) bool {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return IsChannelEnabledForAnyGroupModelForTenant(tenantID, isDefault, groups, modelName, channelID)
}

func IsChannelEnabledForAnyGroupModelForTenant(tenantID int, isDefault bool, groups []string, modelName string, channelID int) bool {
	if len(groups) == 0 {
		return false
	}
	for _, g := range groups {
		if IsChannelEnabledForGroupModelForTenant(tenantID, isDefault, g, modelName, channelID) {
			return true
		}
	}
	return false
}

func isChannelEnabledForGroupModelDB(tenantID int, isDefault bool, group string, modelName string, channelID int) bool {
	var count int64
	err := applyTenantFilter(DB.Model(&Ability{}), "", tenantID, isDefault).
		Where(commonGroupCol+" = ? and model = ? and channel_id = ? and enabled = ?", group, modelName, channelID, true).
		Count(&count).Error
	if err == nil && count > 0 {
		return true
	}
	normalized := ratio_setting.RoutingMatchModelName(modelName)
	if normalized == "" || normalized == modelName {
		return false
	}
	count = 0
	err = applyTenantFilter(DB.Model(&Ability{}), "", tenantID, isDefault).
		Where(commonGroupCol+" = ? and model = ? and channel_id = ? and enabled = ?", group, normalized, channelID, true).
		Count(&count).Error
	return err == nil && count > 0
}

func isChannelIDInList(list []int, channelID int) bool {
	return slices.Contains(list, channelID)
}
