package model

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TenantOption stores a tenant-owned value independently of platform options.
type TenantOption struct {
	TenantID int    `gorm:"primaryKey"`
	Key      string `gorm:"primaryKey;size:190"`
	Value    string
}

// tenantOptionKeys lists the tenant-scoped settings whose business paths read
// the per-tenant value: public notices and chat presets, console content, and
// module visibility. Keys stay out of this set until their consumers actually
// resolve the tenant's value — a tenant Root can only save settings that take
// effect per tenant. Pricing, merchant, reward and group-routing settings keep
// their platform scope until their dedicated tenant tickets wire the reads.
var tenantOptionKeys = map[string]struct{}{
	// Business notices and console content
	"Notice":                                {},
	"Chats":                                 {},
	"console_setting.api_info":              {},
	"console_setting.api_info_enabled":      {},
	"console_setting.uptime_kuma_enabled":   {},
	"console_setting.announcements":         {},
	"console_setting.announcements_enabled": {},
	"console_setting.faq":                   {},
	"console_setting.faq_enabled":           {},

	// Check-in rewards
	"checkin_setting.enabled":   {},
	"checkin_setting.min_quota": {},
	"checkin_setting.max_quota": {},

	// Group routing and pricing
	"GroupRatio":          {},
	"GroupGroupRatio":     {},
	"UserUsableGroups":    {},
	"AutoGroups":          {},
	"MaxTokenAutoGroups":  {},
	"DefaultUseAutoGroup": {},
	"group_ratio_setting.group_special_usable_group": {},

	// Payment merchants & EPay top-up
	"PayAddress":                            {},
	"EpayId":                                {},
	"EpayKey":                               {},
	"CustomCallbackAddress":                 {},
	"Price":                                 {},
	"MinTopUp":                              {},
	"PayMethods":                            {},
	"TopUpLink":                             {},
	"TopupGroupRatio":                       {},
	operation_setting.EpaySignTypeOptionKey: {},
	operation_setting.EpayMerchantPrivateKeyOptionKey: {},
	operation_setting.EpayPlatformPublicKeyOptionKey:  {},
	"payment_setting.amount_options":                  {},
	"payment_setting.amount_discount":                 {},

	// Stripe and Creem payment gateways
	"StripeApiSecret":             {},
	"StripeWebhookSecret":         {},
	"StripePriceId":               {},
	"StripeUnitPrice":             {},
	"StripeMinTopUp":              {},
	"StripePromotionCodesEnabled": {},
	"CreemApiKey":                 {},
	"CreemProducts":               {},
	"CreemTestMode":               {},
	"CreemWebhookSecret":          {},

	// Waffo and Waffo Pancake payment gateways
	"WaffoEnabled":           {},
	"WaffoApiKey":            {},
	"WaffoPrivateKey":        {},
	"WaffoPublicCert":        {},
	"WaffoSandboxPublicCert": {},
	"WaffoSandboxApiKey":     {},
	"WaffoSandboxPrivateKey": {},
	"WaffoSandbox":           {},
	"WaffoMerchantId":        {},
	"WaffoNotifyUrl":         {},
	"WaffoReturnUrl":         {},
	"WaffoCurrency":          {},
	"WaffoUnitPrice":         {},
	"WaffoMinTopUp":          {},
	"WaffoPayMethods":        {},
	"WaffoPancakeMerchantID": {},
	"WaffoPancakePrivateKey": {},
	"WaffoPancakeReturnURL":  {},
	"WaffoPancakeUnitPrice":  {},
	"WaffoPancakeMinTopUp":   {},
	"WaffoPancakeStoreID":    {},
	"WaffoPancakeProductID":  {},

	// Request processing instances
	request_plugin_setting.InstancesOption: {},

	// Module visibility
	"HeaderNavModules":    {},
	"SidebarModulesAdmin": {},
}

// IsTenantOptionKey reports whether key is stored and applied per tenant.
func IsTenantOptionKey(key string) bool {
	_, ok := tenantOptionKeys[key]
	return ok || IsModelPricingOption(key)
}

// tenantOptionDefaults holds the program built-in values a tenant without a
// stored row starts from. It is recorded once at startup before stored options
// are applied, so a new tenant never inherits another tenant's configuration.
var tenantOptionDefaults atomic.Pointer[map[string]string]

// CaptureTenantOptionDefaults freezes the program built-in values of the
// tenant-scoped settings currently in the option map. Call it before stored
// options are applied.
func CaptureTenantOptionDefaults() {
	defaults := make(map[string]string)
	common.OptionMapRWMutex.RLock()
	for k, v := range common.OptionMap {
		if IsTenantOptionKey(k) {
			defaults[k] = v
		}
	}
	common.OptionMapRWMutex.RUnlock()
	tenantOptionDefaults.Store(&defaults)
}

// TenantOptions returns the effective tenant configuration: the program
// defaults with stored rows overlaid. An absent row keeps the program default,
// so an explicit zero value stays distinguishable from a missing one.
func TenantOptions(tenantID int) (map[string]string, error) {
	values := map[string]string{}
	if defaults := tenantOptionDefaults.Load(); defaults != nil {
		maps.Copy(values, *defaults)
	}
	if _, ok := values["Notice"]; !ok {
		values["Notice"] = ""
	}
	var options []TenantOption
	if err := DB.Where("tenant_id = ?", tenantID).Find(&options).Error; err != nil {
		return nil, err
	}
	for _, option := range options {
		if !IsTenantOptionKey(option.Key) {
			continue
		}
		values[option.Key] = option.Value
	}
	return values, nil
}

// UpdateTenantOption validates and stores one tenant-scoped setting. Writes
// for the default tenant commit the tenant row and the legacy options row in
// one transaction — the legacy interfaces and the tenant console must never
// observe different values — and then refresh the in-memory runtime the way a
// legacy option save does.
func UpdateTenantOption(tenantID int, key, value string) error {
	if tenantID <= 0 || !IsTenantOptionKey(key) {
		return fmt.Errorf("invalid tenant option")
	}
	if IsModelPricingOption(key) {
		var target Tenant
		if err := DB.First(&target, tenantID).Error; err != nil {
			return err
		}
		if target.Slug == "default" {
			return UpdateModelPricingOptions(map[string]string{key: value})
		}
		return UpdateTenantModelPricingOptions(tenantID, map[string]string{key: value})
	}
	var target Tenant
	if err := DB.Select("id", "slug").First(&target, tenantID).Error; err != nil {
		return err
	}
	isDefault := target.Slug == "default"
	if err := validateTenantOptionForTenant(tenantID, isDefault, key, value); err != nil {
		return err
	}
	var refreshRuntime bool
	if err := DB.Transaction(func(tx *gorm.DB) error {
		var txTarget Tenant
		if err := tx.First(&txTarget, tenantID).Error; err != nil {
			return err
		}
		if err := upsertTenantOptionRow(tx, tenantID, key, value); err != nil {
			return err
		}
		if txTarget.Slug != "default" {
			return nil
		}
		// The default tenant backs the unscoped legacy interfaces, so its
		// values also stay in the legacy store.
		refreshRuntime = true
		var option Option
		if err := tx.FirstOrCreate(&option, Option{Key: key}).Error; err != nil {
			return err
		}
		option.Value = value
		return tx.Save(&option).Error
	}); err != nil {
		return err
	}
	if !refreshRuntime {
		return nil
	}
	return publishDefaultTenantOption(key)
}

// defaultTenantOptionPublishMutex serializes the runtime refreshes of
// default-tenant settings — the save path's post-commit publishes and the
// background reload's applies — so their committed reads and map updates
// cannot interleave.
var defaultTenantOptionPublishMutex sync.Mutex

// applyCommittedDefaultTenantOption refreshes the in-process runtime for one
// default-tenant setting to the value committed at this moment. Two saves
// commit in either order relative to their refreshes, and a background reload
// applies a snapshot read before a concurrent save committed, so the committed
// legacy row is re-read under the lock: whichever refresh runs last, the
// runtime ends on the newest committed value instead of reverting to an
// older one.
func applyCommittedDefaultTenantOption(key string) error {
	defaultTenantOptionPublishMutex.Lock()
	defer defaultTenantOptionPublishMutex.Unlock()
	var option Option
	if err := DB.Where(&Option{Key: key}).First(&option).Error; err != nil {
		return fmt.Errorf("read committed tenant option %q: %w", key, err)
	}
	return updateOptionMap(key, option.Value)
}

// publishDefaultTenantOption refreshes the in-process runtime for one
// default-tenant setting after its dual write committed, and queues the option
// reload that carries the change to the other nodes.
func publishDefaultTenantOption(key string) error {
	err := applyCommittedDefaultTenantOption(key)
	BumpSyncTopic(SyncTopicOptions)
	return err
}

// UpdateDefaultTenantOption stores one tenant-scoped setting for the default
// tenant that backs the unscoped legacy interfaces. Invalid values fail before
// any lookup or write.
func UpdateDefaultTenantOption(key, value string) error {
	if err := validateTenantOption(key, value); err != nil {
		return err
	}
	defaultID, err := defaultTenantID(DB)
	if err != nil {
		return err
	}
	return UpdateTenantOption(defaultID, key, value)
}

func upsertTenantOptionRow(db *gorm.DB, tenantID int, key, value string) error {
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}, {Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&TenantOption{TenantID: tenantID, Key: key, Value: value}).Error
}

func defaultTenantID(db *gorm.DB) (int, error) {
	if db == nil {
		return 0, gorm.ErrRecordNotFound
	}
	if db.Dialector != nil && db.Dialector.Name() == "postgres" && db.Statement != nil {
		if _, isTx := db.Statement.ConnPool.(gorm.TxCommitter); isTx {
			if !db.Migrator().HasTable(&Tenant{}) {
				return 0, gorm.ErrRecordNotFound
			}
		}
	}
	var tenant Tenant
	if err := db.Where("slug = ?", "default").First(&tenant).Error; err != nil {
		return 0, err
	}
	return tenant.ID, nil
}

// validateTenantOption applies the same value rules as the platform settings
// entry, without touching the in-memory runtime that only the default tenant
// refreshes.
func validateTenantOption(key, value string) error {
	return validateTenantOptionForTenant(0, true, key, value)
}

func validateTenantOptionForTenant(tenantID int, isDefault bool, key, value string) error {
	switch key {
	case operation_setting.EpaySignTypeOptionKey, operation_setting.EpayMerchantPrivateKeyOptionKey, operation_setting.EpayPlatformPublicKeyOptionKey:
		if isDefault || tenantID <= 0 {
			return operation_setting.ValidateEpaySignOption(key, value)
		}
		opts, err := TenantOptions(tenantID)
		if err != nil {
			return err
		}
		return operation_setting.ValidateEpaySignState(
			key,
			value,
			opts[operation_setting.EpaySignTypeOptionKey],
			opts[operation_setting.EpayMerchantPrivateKeyOptionKey],
			opts[operation_setting.EpayPlatformPublicKeyOptionKey],
		)
	}
	if err := validateOptionValue(key, value); err != nil {
		return err
	}
	switch key {
	case "Price":
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
			return common.NewMessage("Invalid parameters")
		}
	case "MinTopUp":
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 0 {
			return common.NewMessage("Invalid parameters")
		}
	case "PayMethods":
		if err := validateJSONOptionShape(key, value, false); err != nil {
			return err
		}
		var methods []map[string]string
		if err := common.UnmarshalJsonStr(value, &methods); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
	case "TopupGroupRatio":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		var ratios map[string]float64
		if err := common.UnmarshalJsonStr(value, &ratios); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
		for groupName, ratio := range ratios {
			if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 {
				return common.NewMessage("group ratio must be not less than 0: {{group}}", map[string]any{"group": groupName})
			}
		}
	case "payment_setting.amount_options":
		if err := validateJSONOptionShape(key, value, false); err != nil {
			return err
		}
		var options []int
		if err := common.UnmarshalJsonStr(value, &options); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
	case "payment_setting.amount_discount":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		var discounts map[int]float64
		if err := common.UnmarshalJsonStr(value, &discounts); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
	case "HeaderNavModules", "SidebarModulesAdmin":
		return validateJSONOptionShape(key, value, true)
	case "Chats":
		return validateJSONOptionShape(key, value, false)
	case "checkin_setting.enabled", "DefaultUseAutoGroup", "StripePromotionCodesEnabled", "CreemTestMode", "WaffoEnabled", "WaffoSandbox":
		if _, err := strconv.ParseBool(value); err != nil {
			return common.NewMessage("Invalid parameters")
		}
	case "StripeUnitPrice", "WaffoUnitPrice", "WaffoPancakeUnitPrice":
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
			return common.NewMessage("Invalid parameters")
		}
	case "StripeMinTopUp", "WaffoMinTopUp", "WaffoPancakeMinTopUp":
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 0 {
			return common.NewMessage("Invalid parameters")
		}
	case "CreemProducts", "WaffoPayMethods":
		if err := validateJSONOptionShape(key, value, false); err != nil {
			return err
		}
	case "GroupRatio":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		return ratio_setting.CheckGroupRatio(value)
	case "GroupGroupRatio":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		var overrides map[string]map[string]float64
		if err := common.UnmarshalJsonStr(value, &overrides); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
		for sourceGroup, targets := range overrides {
			if targets == nil {
				return common.NewMessage("{{key}} entry {{group}} must be a JSON object", map[string]any{"key": key, "group": sourceGroup})
			}
			for targetGroup, ratio := range targets {
				if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 {
					return common.NewMessage("group ratio must be not less than 0: {{group}}", map[string]any{"group": targetGroup})
				}
			}
		}
	case "UserUsableGroups":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		var groups map[string]string
		if err := common.UnmarshalJsonStr(value, &groups); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
	case "group_ratio_setting.group_special_usable_group":
		if err := validateJSONOptionShape(key, value, true); err != nil {
			return err
		}
		var special map[string]map[string]string
		if err := common.UnmarshalJsonStr(value, &special); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
		for groupName, entries := range special {
			if entries == nil {
				return common.NewMessage("{{key}} entry {{group}} must be a JSON object", map[string]any{"key": key, "group": groupName})
			}
		}
	case "AutoGroups":
		if err := validateJSONOptionShape(key, value, false); err != nil {
			return err
		}
		var groups []string
		if err := common.UnmarshalJsonStr(value, &groups); err != nil {
			return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
		}
	case "checkin_setting.min_quota", "checkin_setting.max_quota":
		quota, err := strconv.Atoi(value)
		if err != nil {
			return common.NewMessage("Invalid parameters")
		}
		return common.ValidateWalletQuota(quota)
	case "console_setting.api_info":
		return console_setting.ValidateConsoleSettings(value, "ApiInfo")
	case "console_setting.announcements":
		return console_setting.ValidateConsoleSettings(value, "Announcements")
	case "console_setting.faq":
		return console_setting.ValidateConsoleSettings(value, "FAQ")
	}
	return nil
}

// validateJSONOptionShape rejects a value whose JSON type does not match the
// configuration field, so a bad save cannot silently disable a tenant's
// setting. Numbers, booleans and null are never a valid array.
func validateJSONOptionShape(key, value string, wantObject bool) error {
	var parsed any
	if err := common.Unmarshal([]byte(value), &parsed); err != nil {
		return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
	}
	switch parsed.(type) {
	case map[string]any:
		if wantObject {
			return nil
		}
	case []any:
		if !wantObject {
			return nil
		}
	}
	shape := "a JSON array"
	if wantObject {
		shape = "a JSON object"
	}
	return common.NewMessage("{{key}} must be {{shape}}", map[string]any{"key": key, "shape": shape})
}

type TenantGroupSettings struct {
	UserUsableGroups        map[string]string
	GroupSpecialUsableGroup map[string]map[string]string
	GroupRatios             map[string]float64
	GroupGroupRatios        map[string]map[string]float64
	AutoGroups              []string
	MaxTokenAutoGroups      int
	DefaultUseAutoGroup     bool
}

var tenantGroupSettingKeys = []string{
	"UserUsableGroups",
	"group_ratio_setting.group_special_usable_group",
	"GroupRatio",
	"GroupGroupRatio",
	"AutoGroups",
	"MaxTokenAutoGroups",
	"DefaultUseAutoGroup",
}

func defaultTenantGroupSettings() *TenantGroupSettings {
	return &TenantGroupSettings{
		UserUsableGroups:        setting.DefaultUserUsableGroupsCopy(),
		GroupSpecialUsableGroup: ratio_setting.DefaultGroupSpecialUsableGroupCopy(),
		GroupRatios:             ratio_setting.DefaultGroupRatioCopy(),
		GroupGroupRatios:        ratio_setting.DefaultGroupGroupRatioCopy(),
		AutoGroups:              setting.DefaultAutoGroupsCopy(),
		MaxTokenAutoGroups:      setting.DefaultMaxTokenAutoGroups,
		DefaultUseAutoGroup:     false,
	}
}

func GetTenantGroupSettings(tenantID int, isDefault bool) (*TenantGroupSettings, error) {
	if isDefault || tenantID <= 0 {
		return &TenantGroupSettings{
			UserUsableGroups:        setting.GetUserUsableGroupsCopy(),
			GroupSpecialUsableGroup: ratio_setting.GetGroupRatioSetting().GroupSpecialUsableGroup.ReadAll(),
			GroupRatios:             ratio_setting.GetGroupRatioCopy(),
			GroupGroupRatios:        ratio_setting.GetGroupRatioSetting().GroupGroupRatio.ReadAll(),
			AutoGroups:              setting.GetAutoGroups(),
			MaxTokenAutoGroups:      setting.GetMaxTokenAutoGroups(),
			DefaultUseAutoGroup:     setting.DefaultUseAutoGroup,
		}, nil
	}
	cfg := defaultTenantGroupSettings()
	if DB == nil {
		return cfg, nil
	}
	var rows []TenantOption
	if err := DB.Where("tenant_id = ?", tenantID).Where(commonKeyCol+" IN ?", tenantGroupSettingKeys).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		switch row.Key {
		case "UserUsableGroups":
			var parsed map[string]string
			if err := common.UnmarshalJsonStr(row.Value, &parsed); err == nil && parsed != nil {
				cfg.UserUsableGroups = parsed
			}
		case "group_ratio_setting.group_special_usable_group":
			var parsed map[string]map[string]string
			if err := common.UnmarshalJsonStr(row.Value, &parsed); err == nil && parsed != nil {
				cfg.GroupSpecialUsableGroup = parsed
			}
		case "GroupRatio":
			var parsed map[string]float64
			if err := common.UnmarshalJsonStr(row.Value, &parsed); err == nil && parsed != nil {
				cfg.GroupRatios = parsed
			}
		case "GroupGroupRatio":
			var parsed map[string]map[string]float64
			if err := common.UnmarshalJsonStr(row.Value, &parsed); err == nil && parsed != nil {
				cfg.GroupGroupRatios = parsed
			}
		case "AutoGroups":
			var parsed []string
			if err := common.UnmarshalJsonStr(row.Value, &parsed); err == nil && parsed != nil {
				cfg.AutoGroups = parsed
			}
		case "MaxTokenAutoGroups":
			if count, err := strconv.Atoi(row.Value); err == nil && count > 0 {
				cfg.MaxTokenAutoGroups = count
			}
		case "DefaultUseAutoGroup":
			cfg.DefaultUseAutoGroup = row.Value == "true"
		}
	}
	return cfg, nil
}

// backfillDefaultTenantOptions copies the legacy business settings of the
// options table into the default tenant. Rows the operator never customized
// stay absent, so the default tenant keeps the program default for them and
// explicit zero values keep their meaning.
func backfillDefaultTenantOptions(db *gorm.DB) error {
	tenantID, err := defaultTenantID(db)
	if err != nil {
		return err
	}
	var rows []Option
	if err := db.Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if !IsTenantOptionKey(row.Key) {
			continue
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&TenantOption{TenantID: tenantID, Key: row.Key, Value: row.Value}).Error; err != nil {
			return err
		}
	}
	return nil
}
