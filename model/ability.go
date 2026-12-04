package model

import (
	"sort"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/samber/lo"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Ability struct {
	TenantID  int     `json:"tenant_id" gorm:"primaryKey;autoIncrement:false;not null;default:0;index:idx_ability_tenant_group_model,priority:1"`
	Group     string  `json:"group" gorm:"type:varchar(64);primaryKey;autoIncrement:false;index:idx_ability_tenant_group_model,priority:2"`
	Model     string  `json:"model" gorm:"type:varchar(255);primaryKey;autoIncrement:false;index:idx_ability_tenant_group_model,priority:3"`
	ChannelId int     `json:"channel_id" gorm:"primaryKey;autoIncrement:false;index"`
	Enabled   bool    `json:"enabled"`
	Priority  *int64  `json:"priority" gorm:"bigint;default:0;index"`
	Weight    uint    `json:"weight" gorm:"default:0;index"`
	Tag       *string `json:"tag" gorm:"index"`
}

type AbilityWithChannel struct {
	Ability
	ChannelType int `json:"channel_type"`
}

func GetAllEnableAbilityWithChannels() ([]AbilityWithChannel, error) {
	var abilities []AbilityWithChannel
	err := DB.Table("abilities").
		Select("abilities.*, channels.type as channel_type").
		Joins("left join channels on abilities.channel_id = channels.id").
		Where("abilities.enabled = ?", true).
		Scan(&abilities).Error
	return abilities, err
}

func GetTenantEnableAbilityWithChannels(tenantID int, isDefault bool) ([]AbilityWithChannel, error) {
	var abilities []AbilityWithChannel
	err := applyTenantFilter(DB.Table("abilities"), "abilities", tenantID, isDefault).
		Select("abilities.*, channels.type as channel_type").
		Joins("left join channels on abilities.channel_id = channels.id").
		Where("abilities.enabled = ?", true).
		Scan(&abilities).Error
	return abilities, err
}

func GetGroupEnabledModels(group string) []string {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return GetTenantGroupEnabledModels(tenantID, isDefault, group)
}

func GetTenantGroupEnabledModels(tenantID int, isDefault bool, group string) []string {
	var models []string
	applyTenantFilter(DB.Table("abilities"), "", tenantID, isDefault).
		Where(commonGroupCol+" = ? and enabled = ?", group, true).
		Distinct("model").
		Pluck("model", &models)
	return models
}

// IsModelConfiguredForGroups checks enabled and disabled channel abilities for
// the requested model and its routing name.
func IsModelConfiguredForGroups(groups []string, modelName string) (bool, error) {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return IsModelConfiguredForTenantGroups(tenantID, isDefault, groups, modelName)
}

func IsModelConfiguredForTenantGroups(tenantID int, isDefault bool, groups []string, modelName string) (bool, error) {
	names := []string{modelName}
	if normalized := ratio_setting.RoutingMatchModelName(modelName); normalized != "" && normalized != modelName {
		names = append(names, normalized)
	}
	var ability Ability
	result := applyTenantFilter(DB, "", tenantID, isDefault).
		Select("channel_id").
		Where(map[string]any{"group": groups, "model": names}).
		Limit(1).
		Find(&ability)
	return result.RowsAffected > 0, result.Error
}

func GetEnabledModels() []string {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return GetTenantEnabledModels(tenantID, isDefault)
}

func GetTenantEnabledModels(tenantID int, isDefault bool) []string {
	var models []string
	applyTenantFilter(DB.Table("abilities"), "", tenantID, isDefault).
		Where("enabled = ?", true).
		Distinct("model").
		Pluck("model", &models)
	return models
}

func GetAllEnableAbilities() []Ability {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return GetTenantEnableAbilities(tenantID, isDefault)
}

func GetTenantEnableAbilities(tenantID int, isDefault bool) []Ability {
	var abilities []Ability
	applyTenantFilter(DB, "", tenantID, isDefault).Find(&abilities, "enabled = ?", true)
	return abilities
}

func GetChannel(
	group string,
	model string,
	retry int,
	filters []dto.ChannelFilter,
) (*Channel, error) {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return GetTenantChannel(tenantID, isDefault, group, model, retry, filters)
}

func GetTenantChannel(
	tenantID int,
	isDefault bool,
	group string,
	model string,
	retry int,
	filters []dto.ChannelFilter,
) (*Channel, error) {
	if retry < 0 {
		retry = 0
	}
	var abilities []Ability
	err := applyTenantFilter(DB, "", tenantID, isDefault).
		Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, model, true).
		Order("priority DESC, weight DESC").
		Find(&abilities).Error
	if err != nil {
		return nil, err
	}
	abilities = filterAbilitiesByConstraints(abilities, model, filters)
	if normalized := ratio_setting.RoutingMatchModelName(model); len(abilities) == 0 && normalized != "" && normalized != model {
		err = applyTenantFilter(DB, "", tenantID, isDefault).
			Where(commonGroupCol+" = ? and model = ? and enabled = ?", group, normalized, true).
			Order("priority DESC, weight DESC").
			Find(&abilities).Error
		if err != nil {
			return nil, err
		}
		abilities = filterAbilitiesByConstraints(abilities, model, filters)
	}
	if len(abilities) > 0 {
		priorities := make([]int64, 0)
		seen := make(map[int64]bool)
		for _, ability := range abilities {
			priority := int64(0)
			if ability.Priority != nil {
				priority = *ability.Priority
			}
			if !seen[priority] {
				seen[priority] = true
				priorities = append(priorities, priority)
			}
		}
		sort.Slice(priorities, func(i, j int) bool { return priorities[i] > priorities[j] })
		if retry >= len(priorities) {
			retry = len(priorities) - 1
		}
		targetPriority := priorities[retry]
		abilities = lo.Filter(abilities, func(ability Ability, _ int) bool {
			return ability.Priority == nil && targetPriority == 0 || ability.Priority != nil && *ability.Priority == targetPriority
		})
	}
	channel := Channel{}
	if len(abilities) > 0 {
		weightSum := uint(0)
		for _, ability_ := range abilities {
			weightSum += ability_.Weight + 10
		}
		weight := common.GetRandomInt(int(weightSum))
		for _, ability_ := range abilities {
			weight -= int(ability_.Weight) + 10
			if weight <= 0 {
				channel.Id = ability_.ChannelId
				break
			}
		}
	} else {
		return nil, nil
	}
	err = applyTenantFilter(DB, "", tenantID, isDefault).First(&channel, "id = ?", channel.Id).Error
	return &channel, err
}

// filterAbilitiesByConstraints applies the same ChannelSatisfiesFilters
// predicate used by the memory-cache path. A failed channel lookup fails
// closed when a task-plugin identity is required and fails open otherwise.
func filterAbilitiesByConstraints(abilities []Ability, modelName string, filters []dto.ChannelFilter) []Ability {
	if len(abilities) == 0 {
		return nil
	}

	channelIds := make([]int, 0, len(abilities))
	seen := make(map[int]struct{}, len(abilities))
	for _, ability := range abilities {
		if _, ok := seen[ability.ChannelId]; ok {
			continue
		}
		seen[ability.ChannelId] = struct{}{}
		channelIds = append(channelIds, ability.ChannelId)
	}

	var channels []*Channel
	if err := DB.Where("id IN ?", channelIds).Find(&channels).Error; err != nil {
		if identityFilterRequiresKey(filters) {
			return nil
		}
		return abilities
	}

	channelsByID := make(map[int]*Channel, len(channels))
	for _, channel := range channels {
		channelsByID[channel.Id] = channel
	}

	filtered := make([]Ability, 0, len(abilities))
	for _, ability := range abilities {
		channel := channelsByID[ability.ChannelId]
		if ok, _ := ChannelSatisfiesFilters(channel, modelName, filters); ok {
			filtered = append(filtered, ability)
		}
	}
	return filtered
}

func identityFilterRequiresKey(filters []dto.ChannelFilter) bool {
	for _, filter := range filters {
		if filter.Kind == dto.FilterTaskPluginIdentity && filter.TaskPluginKey != "" {
			return true
		}
	}
	return false
}

func (channel *Channel) AddAbilities(tx *gorm.DB) error {
	models_ := strings.Split(channel.Models, ",")
	groups_ := strings.Split(channel.Group, ",")
	useDB := DB
	if tx != nil {
		useDB = tx
	}
	effectiveTenantID := resolveEffectiveTenantID(useDB, channel.TenantID)
	abilitySet := make(map[string]struct{})
	abilities := make([]Ability, 0, len(models_))
	for _, model := range models_ {
		for _, group := range groups_ {
			key := group + "|" + model
			if _, exists := abilitySet[key]; exists {
				continue
			}
			abilitySet[key] = struct{}{}
			ability := Ability{
				TenantID:  effectiveTenantID,
				Group:     group,
				Model:     model,
				ChannelId: channel.Id,
				Enabled:   channel.Status == common.ChannelStatusEnabled,
				Priority:  channel.Priority,
				Weight:    uint(channel.GetWeight()),
				Tag:       channel.Tag,
			}
			abilities = append(abilities, ability)
		}
	}
	if len(abilities) == 0 {
		return nil
	}
	for _, chunk := range lo.Chunk(abilities, 50) {
		err := useDB.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error
		if err != nil {
			return err
		}
	}
	return nil
}

func (channel *Channel) DeleteAbilities() error {
	return DB.Where("channel_id = ?", channel.Id).Delete(&Ability{}).Error
}

// UpdateAbilities updates abilities of this channel.
// Make sure the channel is completed before calling this function.
func (channel *Channel) UpdateAbilities(tx *gorm.DB) error {
	isNewTx := false
	// 如果没有传入事务，创建新的事务
	if tx == nil {
		tx = DB.Begin()
		if tx.Error != nil {
			return tx.Error
		}
		isNewTx = true
		defer func() {
			if r := recover(); r != nil {
				tx.Rollback()
			}
		}()
	}

	// First delete all abilities of this channel
	err := tx.Where("channel_id = ?", channel.Id).Delete(&Ability{}).Error
	if err != nil {
		if isNewTx {
			tx.Rollback()
		}
		return err
	}

	// Then add new abilities
	effectiveTenantID := resolveEffectiveTenantID(tx, channel.TenantID)
	models_ := channel.GetModels()
	groups_ := strings.Split(channel.Group, ",")
	abilitySet := make(map[string]struct{})
	abilities := make([]Ability, 0, len(models_))
	for _, model := range models_ {
		for _, group := range groups_ {
			key := group + "|" + model
			if _, exists := abilitySet[key]; exists {
				continue
			}
			abilitySet[key] = struct{}{}
			ability := Ability{
				TenantID:  effectiveTenantID,
				Group:     group,
				Model:     model,
				ChannelId: channel.Id,
				Enabled:   channel.Status == common.ChannelStatusEnabled,
				Priority:  channel.Priority,
				Weight:    uint(channel.GetWeight()),
				Tag:       channel.Tag,
			}
			abilities = append(abilities, ability)
		}
	}

	if len(abilities) > 0 {
		for _, chunk := range lo.Chunk(abilities, 50) {
			err = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&chunk).Error
			if err != nil {
				if isNewTx {
					tx.Rollback()
				}
				return err
			}
		}
	}

	// 如果是新创建的事务，需要提交
	if isNewTx {
		return tx.Commit().Error
	}

	return nil
}

func UpdateAbilityStatus(channelId int, status bool) error {
	return DB.Model(&Ability{}).Where("channel_id = ?", channelId).Select("enabled").Update("enabled", status).Error
}

func UpdateAbilityStatusByTag(tag string, status bool) error {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return UpdateAbilityStatusByTagForTenant(tenantID, isDefault, tag, status)
}

func UpdateAbilityStatusByTagForTenant(tenantID int, isDefault bool, tag string, status bool) error {
	return applyTenantFilter(DB.Model(&Ability{}), "", tenantID, isDefault).
		Where("tag = ?", tag).
		Select("enabled").
		Update("enabled", status).Error
}

func UpdateAbilityByTag(tag string, newTag *string, priority *int64, weight *uint) error {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return UpdateAbilityByTagForTenant(tenantID, isDefault, tag, newTag, priority, weight)
}

func UpdateAbilityByTagForTenant(tenantID int, isDefault bool, tag string, newTag *string, priority *int64, weight *uint) error {
	ability := Ability{}
	if newTag != nil {
		ability.Tag = newTag
	}
	if priority != nil {
		ability.Priority = priority
	}
	if weight != nil {
		ability.Weight = *weight
	}
	return applyTenantFilter(DB.Model(&Ability{}), "", tenantID, isDefault).
		Where("tag = ?", tag).
		Updates(ability).Error
}

var fixLock = sync.Mutex{}

func FixAbility() (int, int, error) {
	lock := fixLock.TryLock()
	if !lock {
		return 0, 0, common.NewMessage("A repair task is already running. Please try again later")
	}
	defer fixLock.Unlock()

	if err := DB.Where("1 = 1").Delete(&Ability{}).Error; err != nil {
		common.SysLog(common.LogText("Delete abilities failed: %s", err.Error()))
		return 0, 0, err
	}
	var channels []*Channel
	err := DB.Model(&Channel{}).Find(&channels).Error
	if err != nil {
		return 0, 0, err
	}
	successCount, failCount := rebuildChannelAbilities(channels)
	InitChannelCache()
	BumpSyncTopic(SyncTopicChannels)
	return successCount, failCount, nil
}

func FixTenantAbility(tenantID int, isDefault bool) (int, int, error) {
	lock := fixLock.TryLock()
	if !lock {
		return 0, 0, common.NewMessage("A repair task is already running. Please try again later")
	}
	defer fixLock.Unlock()

	if err := applyTenantFilter(DB, "", tenantID, isDefault).Delete(&Ability{}).Error; err != nil {
		common.SysLog(common.LogText("Delete abilities failed: %s", err.Error()))
		return 0, 0, err
	}
	var channels []*Channel
	if err := applyTenantFilter(DB.Model(&Channel{}), "", tenantID, isDefault).Find(&channels).Error; err != nil {
		return 0, 0, err
	}
	successCount, failCount := rebuildChannelAbilities(channels)
	InitChannelCache()
	BumpSyncTopic(SyncTopicChannels)
	return successCount, failCount, nil
}

func rebuildChannelAbilities(channels []*Channel) (int, int) {
	if len(channels) == 0 {
		return 0, 0
	}
	successCount := 0
	failCount := 0
	for _, chunk := range lo.Chunk(channels, 50) {
		ids := lo.Map(chunk, func(c *Channel, _ int) int { return c.Id })
		err := DB.Where("channel_id IN ?", ids).Delete(&Ability{}).Error
		if err != nil {
			common.SysLog(common.LogText("Delete abilities failed: %s", err.Error()))
			failCount += len(chunk)
			continue
		}
		for _, channel := range chunk {
			err = channel.AddAbilities(nil)
			if err != nil {
				common.SysLog(common.LogText("Add abilities for channel %d failed: %s", channel.Id, err.Error()))
				failCount++
			} else {
				successCount++
			}
		}
	}
	return successCount, failCount
}
