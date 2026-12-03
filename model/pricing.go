package model

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/types"
)

type PricingPluginVariant struct {
	PluginKey            string                               `json:"plugin_key"`
	PluginName           string                               `json:"plugin_name"`
	Icon                 string                               `json:"icon,omitempty"`
	BillingExpr          string                               `json:"billing_expr"`
	BillingMode          string                               `json:"billing_mode"`
	BillingUsageSchema   map[string]jsplugin.UsageFieldSchema `json:"billing_usage_schema"`
	BillingUsageExamples []jsplugin.UsageExample              `json:"billing_usage_examples,omitempty"`
}

type Pricing struct {
	BillingPluginVariants  []PricingPluginVariant               `json:"billing_plugin_variants,omitempty"`
	ModelName              string                               `json:"model_name"`
	Description            string                               `json:"description,omitempty"`
	Icon                   string                               `json:"icon,omitempty"`
	Tags                   string                               `json:"tags,omitempty"`
	VendorID               int                                  `json:"vendor_id,omitempty"`
	QuotaType              int                                  `json:"quota_type"`
	ModelRatio             float64                              `json:"model_ratio"`
	ModelPrice             float64                              `json:"model_price"`
	OwnerBy                string                               `json:"owner_by"`
	CompletionRatio        float64                              `json:"completion_ratio"`
	CacheRatio             *float64                             `json:"cache_ratio,omitempty"`
	CreateCacheRatio       *float64                             `json:"create_cache_ratio,omitempty"`
	ImageRatio             *float64                             `json:"image_ratio,omitempty"`
	AudioRatio             *float64                             `json:"audio_ratio,omitempty"`
	AudioCompletionRatio   *float64                             `json:"audio_completion_ratio,omitempty"`
	EnableGroup            []string                             `json:"enable_groups"`
	SupportedEndpointTypes []constant.EndpointType              `json:"supported_endpoint_types"`
	BillingMode            string                               `json:"billing_mode,omitempty"`
	BillingExpr            string                               `json:"billing_expr,omitempty"`
	BillingUsageSchema     map[string]jsplugin.UsageFieldSchema `json:"billing_usage_schema,omitempty"`
	BillingUsageExamples   []jsplugin.UsageExample              `json:"billing_usage_examples,omitempty"`
	PricingVersion         string                               `json:"pricing_version,omitempty"`
	// OrdinaryPricing reports that requests outside the plugin variants still
	// pay the model-level price: chat requests to a plugin relaying the model,
	// or requests to ordinary channels.
	OrdinaryPricing bool `json:"ordinary_pricing,omitempty"`
}

type PricingVendor struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
}

var (
	pricingMap           []Pricing
	vendorsList          []PricingVendor
	supportedEndpointMap map[string]common.EndpointInfo
	lastGetPricingTime   time.Time
	updatePricingLock    sync.Mutex

	// 缓存映射：模型名 -> 启用分组 / 计费类型
	modelEnableGroups     = make(map[string][]string)
	modelQuotaTypeMap     = make(map[string]int)
	modelEnableGroupsLock = sync.RWMutex{}

	tenantPricingCache = make(map[int]*tenantPricingSnapshot)
)

type tenantPricingSnapshot struct {
	pricing              []Pricing
	vendors              []PricingVendor
	supportedEndpointMap map[string]common.EndpointInfo
	updatedAt            time.Time
}

var (
	modelSupportEndpointTypes = make(map[string][]constant.EndpointType)
	modelSupportEndpointsLock = sync.RWMutex{}
)

func GetPricing() []Pricing {
	if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
		updatePricingLock.Lock()
		defer updatePricingLock.Unlock()
		// Double check after acquiring the lock
		if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
			modelSupportEndpointsLock.Lock()
			defer modelSupportEndpointsLock.Unlock()
			updatePricing()
		}
	}
	return pricingMap
}

func InvalidatePricingCache() {
	updatePricingLock.Lock()
	defer updatePricingLock.Unlock()

	pricingMap = nil
	vendorsList = nil
	lastGetPricingTime = time.Time{}
	clear(tenantPricingCache)
}

func getTenantPricingSnapshot(tenantID int) *tenantPricingSnapshot {
	updatePricingLock.Lock()
	defer updatePricingLock.Unlock()

	if snap, ok := tenantPricingCache[tenantID]; ok && time.Since(snap.updatedAt) <= time.Minute*1 {
		return snap
	}

	enableAbilities, err := GetTenantEnableAbilityWithChannels(tenantID, false)
	if err != nil {
		common.SysLog(common.LogText("GetTenantEnableAbilityWithChannels error: %v", err))
		return &tenantPricingSnapshot{}
	}
	var allMeta []Model
	_ = applyTenantFilter(DB, "", tenantID, false).Find(&allMeta).Error
	var vendors []Vendor
	_ = applyTenantFilter(DB, "", tenantID, false).Find(&vendors).Error

	values, err := readTenantModelPricingMaps(DB, tenantID)
	if err != nil {
		common.SysLog(common.LogText("readTenantModelPricingMaps error: %v", err))
		values = defaultPricingMaps()
	}

	pricing, vendorList, endpoints, _ := buildPricingData(enableAbilities, allMeta, vendors, pricingLookup{tenantValues: values})
	snap := &tenantPricingSnapshot{
		pricing:              pricing,
		vendors:              vendorList,
		supportedEndpointMap: endpoints,
		updatedAt:            time.Now(),
	}
	tenantPricingCache[tenantID] = snap
	return snap
}

func GetPricingForTenant(tenantID int, isDefault bool) []Pricing {
	if isDefault || tenantID <= 0 {
		return GetPricing()
	}
	return getTenantPricingSnapshot(tenantID).pricing
}

func GetVendorsForTenant(tenantID int, isDefault bool) []PricingVendor {
	if isDefault || tenantID <= 0 {
		return GetVendors()
	}
	return getTenantPricingSnapshot(tenantID).vendors
}

func GetSupportedEndpointMapForTenant(tenantID int, isDefault bool) map[string]common.EndpointInfo {
	if isDefault || tenantID <= 0 {
		return GetSupportedEndpointMap()
	}
	return getTenantPricingSnapshot(tenantID).supportedEndpointMap
}

// GetVendors 返回当前定价接口使用到的供应商信息
func GetVendors() []PricingVendor {
	if time.Since(lastGetPricingTime) > time.Minute*1 || len(pricingMap) == 0 {
		// 保证先刷新一次
		GetPricing()
	}
	return vendorsList
}

func GetModelSupportEndpointTypes(model string) []constant.EndpointType {
	if model == "" {
		return make([]constant.EndpointType, 0)
	}
	modelSupportEndpointsLock.RLock()
	defer modelSupportEndpointsLock.RUnlock()
	if endpoints, ok := modelSupportEndpointTypes[model]; ok {
		return endpoints
	}
	return make([]constant.EndpointType, 0)
}

func getPricingEndpointTypesForAbility(ability AbilityWithChannel, advancedCustomConfigs map[int]*dto.AdvancedCustomConfig) []constant.EndpointType {
	if !pricingUsesRelayRoutes(ability.ChannelType) {
		return common.GetEndpointTypesByChannelType(ability.ChannelType, ability.Model)
	}
	if config := advancedCustomConfigs[ability.ChannelId]; config != nil {
		endpoints := config.SupportedEndpointTypesForModel(ability.Model)
		// A task plugin channel also serves the task models of its plugin,
		// which its relay routes may leave out.
		if len(endpoints) > 0 || ability.ChannelType == constant.ChannelTypeAdvancedCustom {
			return endpoints
		}
	}
	return common.GetEndpointTypesByChannelType(ability.ChannelType, ability.Model)
}

// pricingUsesRelayRoutes reports a channel type whose endpoints come from its
// relay routes: Advanced Custom settings, or a task plugin's meta.relay.
func pricingUsesRelayRoutes(channelType int) bool {
	return channelType == constant.ChannelTypeAdvancedCustom || channelType == constant.ChannelTypeTaskPlugin
}

// loadPricingAdvancedCustomConfigs runs inside updatePricing while
// updatePricingLock is held, and nests channelSyncLock.RLock. This defines the
// global lock order updatePricingLock -> channelSyncLock: any code path holding
// channelSyncLock must release it before touching the pricing cache (see
// InitChannelCache / CacheUpdateChannel), otherwise it deadlocks.
// The returned configs are pointers shared with the channel cache; they are
// replaced wholesale on update and never mutated in place, so reading them after
// RUnlock is safe.
func loadPricingAdvancedCustomConfigs(enableAbilities []AbilityWithChannel) map[int]*dto.AdvancedCustomConfig {
	channelIDs := make([]int, 0)
	seen := make(map[int]struct{})
	for _, ability := range enableAbilities {
		if !pricingUsesRelayRoutes(ability.ChannelType) {
			continue
		}
		if _, exists := seen[ability.ChannelId]; exists {
			continue
		}
		seen[ability.ChannelId] = struct{}{}
		channelIDs = append(channelIDs, ability.ChannelId)
	}
	if len(channelIDs) == 0 {
		return nil
	}

	configs := make(map[int]*dto.AdvancedCustomConfig, len(channelIDs))
	if common.MemoryCacheEnabled {
		channelSyncLock.RLock()
		defer channelSyncLock.RUnlock()
		for _, channelID := range channelIDs {
			if config := channel2advancedCustomConfig[channelID]; config != nil {
				configs[channelID] = config
			} else if channel := channelsIDM[channelID]; channel != nil {
				if config := channelRelayConfig(channel); config != nil {
					configs[channelID] = config
				}
			}
		}
		return configs
	}

	for _, channelID := range channelIDs {
		channel, err := CacheGetChannel(channelID)
		if err != nil {
			common.SysLog(common.LogText("load advanced custom channel settings error: channel_id=%d, error=%v", channelID, err))
			continue
		}
		if config := channelRelayConfig(channel); config != nil {
			configs[channelID] = config
			continue
		}
		if channel.Type != constant.ChannelTypeAdvancedCustom {
			continue
		}
		if config := channel.GetOtherSettings().AdvancedCustom; config != nil {
			configs[channelID] = config
		}
	}
	return configs
}

func appendPricingEndpoint(endpoints []string, endpoint string) []string {
	if endpoint == "" || common.StringsContains(endpoints, endpoint) {
		return endpoints
	}
	return append(endpoints, endpoint)
}

type pricingLookup struct {
	tenantValues map[string]map[string]any
}

func lookupFloat(values map[string]map[string]any, key, name string) (float64, bool) {
	raw, ok := values[key][name]
	if !ok {
		return 0, false
	}
	v, ok := raw.(float64)
	return v, ok
}

func lookupString(values map[string]map[string]any, key, name string) (string, bool) {
	raw, ok := values[key][name]
	if !ok {
		return "", false
	}
	v, ok := raw.(string)
	return v, ok
}

func (l pricingLookup) getModelPrice(model string) (float64, bool) {
	if l.tenantValues == nil {
		return ratio_setting.GetModelPrice(model, false)
	}
	return lookupFloat(l.tenantValues, "ModelPrice", ratio_setting.FormatMatchingModelName(model))
}

func (l pricingLookup) getModelRatio(model string) float64 {
	if l.tenantValues == nil {
		modelRatio, _, _ := ratio_setting.GetModelRatio(model)
		return modelRatio
	}
	if v, ok := lookupFloat(l.tenantValues, "ModelRatio", ratio_setting.FormatMatchingModelName(model)); ok {
		return v
	}
	return 37.5
}

func (l pricingLookup) getCompletionRatio(model string) float64 {
	if l.tenantValues == nil {
		return ratio_setting.GetCompletionRatio(model)
	}
	var configured *float64
	if v, ok := lookupFloat(l.tenantValues, "CompletionRatio", ratio_setting.FormatMatchingModelName(model)); ok {
		configured = &v
	}
	return ratio_setting.ResolveCompletionRatio(model, configured).Ratio
}

func (l pricingLookup) getCacheRatio(model string) (float64, bool) {
	if l.tenantValues == nil {
		return ratio_setting.GetCacheRatio(model)
	}
	return lookupFloat(l.tenantValues, "CacheRatio", model)
}

func (l pricingLookup) getCreateCacheRatio(model string) (float64, bool) {
	if l.tenantValues == nil {
		return ratio_setting.GetCreateCacheRatio(model)
	}
	return lookupFloat(l.tenantValues, "CreateCacheRatio", model)
}

func (l pricingLookup) getImageRatio(model string) (float64, bool) {
	if l.tenantValues == nil {
		return ratio_setting.GetImageRatio(model)
	}
	return lookupFloat(l.tenantValues, "ImageRatio", model)
}

func (l pricingLookup) getAudioRatio(model string) (float64, bool) {
	if l.tenantValues == nil {
		if ratio_setting.ContainsAudioRatio(model) {
			return ratio_setting.GetAudioRatio(model), true
		}
		return 0, false
	}
	return lookupFloat(l.tenantValues, "AudioRatio", ratio_setting.FormatMatchingModelName(model))
}

func (l pricingLookup) getAudioCompletionRatio(model string) (float64, bool) {
	if l.tenantValues == nil {
		if ratio_setting.ContainsAudioCompletionRatio(model) {
			return ratio_setting.GetAudioCompletionRatio(model), true
		}
		return 0, false
	}
	return lookupFloat(l.tenantValues, "AudioCompletionRatio", ratio_setting.FormatMatchingModelName(model))
}

func (l pricingLookup) getBillingMode(model string) string {
	if l.tenantValues == nil {
		return billing_setting.GetBillingMode(model)
	}
	if mode, ok := lookupString(l.tenantValues, "billing_setting.billing_mode", model); ok && mode != "" {
		return mode
	}
	if _, builtin := billing_setting.GetBuiltinBillingExpr(model); builtin {
		_, hasPrice := l.getModelPrice(model)
		_, hasRatio := lookupFloat(l.tenantValues, "ModelRatio", ratio_setting.FormatMatchingModelName(model))
		if !hasPrice && !hasRatio {
			return billing_setting.BillingModeTieredExpr
		}
	}
	return ""
}

func (l pricingLookup) getBillingExpr(model string) (string, bool) {
	if l.tenantValues == nil {
		return billing_setting.GetBillingExpr(model)
	}
	if expr, ok := lookupString(l.tenantValues, "billing_setting.billing_expr", model); ok {
		return expr, true
	}
	return billing_setting.GetBuiltinBillingExpr(model)
}

func (l pricingLookup) hasPluginBillingExpr(pluginKey, model string) bool {
	if l.tenantValues == nil {
		_, configured := billing_setting.GetPluginBillingExpr(pluginKey, model)
		return configured
	}
	_, configured := lookupString(l.tenantValues, billing_setting.PluginBillingExprOption, billing_setting.PluginBillingExprKey(pluginKey, model))
	return configured
}

func (l pricingLookup) resolveTaskBillingExpr(pluginKey, model string) (string, bool, bool) {
	if l.tenantValues == nil {
		return billing_setting.ResolveTaskBillingExpr(pluginKey, model, "")
	}
	if pluginKey != "" {
		if expr, found := lookupString(l.tenantValues, billing_setting.PluginBillingExprOption, billing_setting.PluginBillingExprKey(pluginKey, model)); found {
			return expr, true, true
		}
	}
	if l.getBillingMode(model) == billing_setting.BillingModeTieredExpr {
		expr, ok := l.getBillingExpr(model)
		return expr, false, ok
	}
	return "", false, false
}

func updatePricing() {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	enableAbilities, err := GetTenantEnableAbilityWithChannels(tenantID, isDefault)
	if err != nil {
		common.SysLog(common.LogText("GetTenantEnableAbilityWithChannels error: %v", err))
		return
	}
	// 预加载模型元数据与供应商一次，避免循环查询
	var allMeta []Model
	_ = applyTenantFilter(DB, "", tenantID, isDefault).Find(&allMeta).Error
	var vendors []Vendor
	_ = applyTenantFilter(DB, "", tenantID, isDefault).Find(&vendors).Error

	newPricing, newVendors, newSupportedEndpoints, newSupportEndpointTypes := buildPricingData(
		enableAbilities,
		allMeta,
		vendors,
		pricingLookup{},
	)

	modelSupportEndpointTypes = newSupportEndpointTypes
	supportedEndpointMap = newSupportedEndpoints
	vendorsList = newVendors
	pricingMap = newPricing

	// 刷新缓存映射，供高并发快速查询
	modelEnableGroupsLock.Lock()
	modelEnableGroups = make(map[string][]string)
	modelQuotaTypeMap = make(map[string]int)
	for _, p := range pricingMap {
		modelEnableGroups[p.ModelName] = p.EnableGroup
		modelQuotaTypeMap[p.ModelName] = p.QuotaType
	}
	modelEnableGroupsLock.Unlock()

	lastGetPricingTime = time.Now()
}

func buildPricingData(
	enableAbilities []AbilityWithChannel,
	allMeta []Model,
	vendors []Vendor,
	lookup pricingLookup,
) ([]Pricing, []PricingVendor, map[string]common.EndpointInfo, map[string][]constant.EndpointType) {
	names := make([]string, 0, len(enableAbilities))
	for _, ability := range enableAbilities {
		names = append(names, ability.Model)
	}
	metaMap := resolveModelMetadata(allMeta, names)

	vendorMap := make(map[int]*Vendor)
	for i := range vendors {
		vendorMap[vendors[i].Id] = &vendors[i]
	}

	// 初始化默认供应商映射
	initDefaultVendorMapping(metaMap, vendorMap, enableAbilities)

	// 构建对前端友好的供应商列表
	resultVendors := make([]PricingVendor, 0, len(vendorMap))
	for _, v := range vendorMap {
		resultVendors = append(resultVendors, PricingVendor{
			ID:          v.Id,
			Name:        v.Name,
			Description: v.Description,
			Icon:        v.Icon,
		})
	}

	modelGroupsMap := make(map[string]*types.Set[string])
	pluginGeneration := jsplugin.DefaultRegistry.Generation()
	// Models an ordinary channel serves: neither a task plugin channel nor a
	// legacy channel type that one of the model's plugins claims.
	ordinaryChannelModels := make(map[string]bool)

	for _, ability := range enableAbilities {
		groups, ok := modelGroupsMap[ability.Model]
		if !ok {
			groups = types.NewSet[string]()
			modelGroupsMap[ability.Model] = groups
		}
		groups.Add(ability.Group)
		if ability.ChannelType == constant.ChannelTypeTaskPlugin || ordinaryChannelModels[ability.Model] {
			continue
		}
		claimed := slices.ContainsFunc(pluginGeneration.PluginsByModel(ability.Model), func(plugin *jsplugin.LoadedPlugin) bool {
			return slices.Contains(plugin.Meta.ChannelTypes, ability.ChannelType)
		})
		if !claimed {
			ordinaryChannelModels[ability.Model] = true
		}
	}

	//这里使用切片而不是Set，因为一个模型可能支持多个端点类型，并且第一个端点是优先使用端点
	modelSupportEndpointsStr := make(map[string][]string)
	advancedCustomConfigs := loadPricingAdvancedCustomConfigs(enableAbilities)

	// 先根据已有能力填充原生端点
	for _, ability := range enableAbilities {
		endpoints := modelSupportEndpointsStr[ability.Model]
		channelTypes := getPricingEndpointTypesForAbility(ability, advancedCustomConfigs)
		for _, channelType := range channelTypes {
			if !common.StringsContains(endpoints, string(channelType)) {
				endpoints = append(endpoints, string(channelType))
			}
		}
		modelSupportEndpointsStr[ability.Model] = endpoints
	}

	// 再补充模型自定义端点：若配置有效则追加到已有推断，不再裁剪渠道真实能力
	for modelName, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]any
		if err := common.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			endpoints := modelSupportEndpointsStr[modelName]
			for k, v := range raw {
				switch v.(type) {
				case string, map[string]any:
					endpoints = appendPricingEndpoint(endpoints, k)
				}
			}
			if len(endpoints) > 0 {
				modelSupportEndpointsStr[modelName] = endpoints
			}
		}
	}

	resultSupportEndpointTypes := make(map[string][]constant.EndpointType)
	for model, endpoints := range modelSupportEndpointsStr {
		supportedEndpoints := make([]constant.EndpointType, 0)
		for _, endpointStr := range endpoints {
			endpointType := constant.EndpointType(endpointStr)
			supportedEndpoints = append(supportedEndpoints, endpointType)
		}
		resultSupportEndpointTypes[model] = supportedEndpoints
	}

	// 构建 supportedEndpointMap（默认 + 自定义覆盖）
	resultSupportedEndpoints := make(map[string]common.EndpointInfo)
	// 1. 默认端点
	for _, endpoints := range resultSupportEndpointTypes {
		for _, et := range endpoints {
			if info, ok := common.GetDefaultEndpointInfo(et); ok {
				if _, exists := resultSupportedEndpoints[string(et)]; !exists {
					resultSupportedEndpoints[string(et)] = info
				}
			}
		}
	}
	// 2. 自定义端点（models 表）覆盖默认
	for _, meta := range metaMap {
		if strings.TrimSpace(meta.Endpoints) == "" {
			continue
		}
		var raw map[string]any
		if err := common.Unmarshal([]byte(meta.Endpoints), &raw); err == nil {
			for k, v := range raw {
				switch val := v.(type) {
				case string:
					resultSupportedEndpoints[k] = common.EndpointInfo{Path: val, Method: "POST"}
				case map[string]any:
					ep := common.EndpointInfo{Method: "POST"}
					if p, ok := val["path"].(string); ok {
						ep.Path = p
					}
					if m, ok := val["method"].(string); ok {
						ep.Method = strings.ToUpper(m)
					}
					resultSupportedEndpoints[k] = ep
				default:
					// ignore unsupported types
				}
			}
		}
	}

	resultPricing := make([]Pricing, 0)
	for model, groups := range modelGroupsMap {
		pricing := Pricing{
			ModelName:              model,
			EnableGroup:            groups.Items(),
			SupportedEndpointTypes: resultSupportEndpointTypes[model],
		}

		// 补充模型元数据（描述、标签、供应商、状态）
		if meta, ok := metaMap[model]; ok {
			// 若模型被禁用(status!=1)，则直接跳过，不返回给前端
			if meta.Status != 1 {
				continue
			}
			pricing.Description = meta.Description
			pricing.Icon = meta.Icon
			pricing.Tags = meta.Tags
			pricing.VendorID = meta.VendorID
		}
		modelPrice, findPrice := lookup.getModelPrice(model)
		if findPrice {
			pricing.ModelPrice = modelPrice
			pricing.QuotaType = 1
		} else {
			pricing.ModelRatio = lookup.getModelRatio(model)
			pricing.CompletionRatio = lookup.getCompletionRatio(model)
			pricing.QuotaType = 0
		}
		if cacheRatio, ok := lookup.getCacheRatio(model); ok {
			pricing.CacheRatio = &cacheRatio
		}
		if createCacheRatio, ok := lookup.getCreateCacheRatio(model); ok {
			pricing.CreateCacheRatio = &createCacheRatio
		}
		if imageRatio, ok := lookup.getImageRatio(model); ok {
			pricing.ImageRatio = &imageRatio
		}
		if audioRatio, ok := lookup.getAudioRatio(model); ok {
			pricing.AudioRatio = &audioRatio
		}
		if audioCompletionRatio, ok := lookup.getAudioCompletionRatio(model); ok {
			pricing.AudioCompletionRatio = &audioCompletionRatio
		}
		if billingMode := lookup.getBillingMode(model); billingMode == "tiered_expr" {
			if expr, ok := lookup.getBillingExpr(model); ok && strings.TrimSpace(expr) != "" {
				pricing.BillingMode = billingMode
				pricing.BillingExpr = expr
			}
		} else if target, resolved := ResolveTaskModelAlias(pluginGeneration, model); resolved && target.Declared != "" {
			if tailMode := lookup.getBillingMode(target.Declared); tailMode == "tiered_expr" {
				if expr, ok := lookup.getBillingExpr(target.Declared); ok && strings.TrimSpace(expr) != "" {
					pricing.BillingMode = tailMode
					pricing.BillingExpr = expr
				}
			}
		}
		usageModel := model
		plugin, ok := pluginGeneration.GetByModel(model)
		if !ok {
			if target, resolved := ResolveTaskModelAlias(pluginGeneration, model); resolved {
				plugin, ok = pluginGeneration.Get(target.PluginKey)
				usageModel = target.Declared
			}
		}
		if ok && plugin != nil {
			usageSchema, usageExamples := plugin.Meta.UsageForModel(usageModel)
			pricing.BillingUsageSchema = jsplugin.CloneUsageSchema(usageSchema)
			pricing.BillingUsageExamples = jsplugin.CloneUsageExamples(usageExamples)
		}
		providers := pluginGeneration.PluginsByModel(model)
		hasProviderOverride, relayed := false, false
		for _, provider := range providers {
			if lookup.hasPluginBillingExpr(provider.Meta.Key, model) {
				hasProviderOverride = true
			}
			relayed = relayed || provider.Meta.RelaysModel(model)
		}
		// The model-level price may be only a chat price: a provider also
		// relays the model, or the expression reads chat request quantities.
		// List the providers so those whose tasks it cannot price show as
		// unconfigured.
		tieredModel := pricing.BillingMode == billing_setting.BillingModeTieredExpr
		if hasProviderOverride || relayed || tieredModel && (len(providers) >= 2 || billingexpr.UsesChatQuantities(pricing.BillingExpr)) {
			_, defaultPrice := ratio_setting.GetDefaultModelPriceMap()[model]
			perCall := pricing.QuotaType == 1 || defaultPrice
			for _, provider := range providers {
				schema, examples := provider.Meta.UsageForModel(model)
				if schema == nil {
					schema = map[string]jsplugin.UsageFieldSchema{}
				}
				expression, overridden, hasExpression := lookup.resolveTaskBillingExpr(provider.Meta.Key, model)
				relaysModel := provider.Meta.RelaysModel(model)
				mode := billing_setting.BillingModeRatio
				// Inherited ratio pricing prices the provider's tasks per call
				// only; with just a token ratio its tasks have no price.
				if hasExpression || lookup.getBillingMode(model) == billing_setting.BillingModeTieredExpr || relaysModel && !perCall {
					mode = billing_setting.BillingModeTieredExpr
				}
				if mode == billing_setting.BillingModeTieredExpr && (!billing_setting.TaskExprCompatible(expression, schema) || !billing_setting.TaskPriceExpr(expression, overridden, relaysModel)) {
					expression = ""
				}
				pricing.BillingPluginVariants = append(pricing.BillingPluginVariants, PricingPluginVariant{
					PluginKey: provider.Meta.Key, PluginName: provider.Meta.Name, Icon: provider.Meta.Icon,
					BillingExpr: expression, BillingMode: mode,
					BillingUsageSchema: jsplugin.CloneUsageSchema(schema), BillingUsageExamples: jsplugin.CloneUsageExamples(examples),
				})
			}
			// An expression reading u() prices tasks only; ordinary requests
			// reject it.
			pricing.OrdinaryPricing = (relayed || ordinaryChannelModels[model]) && !(tieredModel && billingexpr.UsedVars(pricing.BillingExpr)["u"])
		}
		resultPricing = append(resultPricing, pricing)
	}

	// 防止大更新后数据不通用
	if len(resultPricing) > 0 {
		resultPricing[0].PricingVersion = "5a90f2b86c08bd983a9a2e6d66c255f4eaef9c4bc934386d2b6ae84ef0ff1f1f"
	}

	return resultPricing, resultVendors, resultSupportedEndpoints, resultSupportEndpointTypes
}

// GetSupportedEndpointMap 返回全局端点到路径的映射
func GetSupportedEndpointMap() map[string]common.EndpointInfo {
	return supportedEndpointMap
}
