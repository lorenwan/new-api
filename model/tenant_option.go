package model

import (
	"fmt"
	"maps"
	"strings"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/console_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TenantOption stores a tenant-owned value independently of platform options.
type TenantOption struct {
	TenantID int    `gorm:"primaryKey"`
	Key      string `gorm:"primaryKey;size:190"`
	Value    string `gorm:"type:text"`
}

// tenantOptionKeys lists every tenant-scoped setting: pricing, merchants and
// rewards, group routing, business notices and content, and module visibility.
// Platform settings (site, authentication, instance infrastructure) are
// everything else and keep living in the options table.
var tenantOptionKeys = map[string]struct{}{
	// Pricing
	"ModelPrice":                            {},
	"ModelRatio":                            {},
	"CompletionRatio":                       {},
	"CacheRatio":                            {},
	"CreateCacheRatio":                      {},
	"ImageRatio":                            {},
	"AudioRatio":                            {},
	"AudioCompletionRatio":                  {},
	"ExposeRatioEnabled":                    {},
	"billing_setting.billing_mode":          {},
	"billing_setting.billing_expr":          {},
	billing_setting.PluginBillingExprOption: {},
	operation_setting.ToolPriceOptionKey:    {},

	// Merchants, top-up and rewards
	"PayAddress":                  {},
	"CustomCallbackAddress":       {},
	"EpayId":                      {},
	"EpayKey":                     {},
	"Price":                       {},
	"USDExchangeRate":             {},
	"MinTopUp":                    {},
	"TopUpLink":                   {},
	"TopupGroupRatio":             {},
	"PayMethods":                  {},
	"StripeMinTopUp":              {},
	"StripeApiSecret":             {},
	"StripeWebhookSecret":         {},
	"StripePriceId":               {},
	"StripeUnitPrice":             {},
	"StripePromotionCodesEnabled": {},
	"CreemApiKey":                 {},
	"CreemProducts":               {},
	"CreemTestMode":               {},
	"CreemWebhookSecret":          {},
	"WaffoEnabled":                {},
	"WaffoApiKey":                 {},
	"WaffoPrivateKey":             {},
	"WaffoPublicCert":             {},
	"WaffoSandboxPublicCert":      {},
	"WaffoSandboxApiKey":          {},
	"WaffoSandboxPrivateKey":      {},
	"WaffoSandbox":                {},
	"WaffoMerchantId":             {},
	"WaffoNotifyUrl":              {},
	"WaffoReturnUrl":              {},
	"WaffoSubscriptionReturnUrl":  {},
	"WaffoCurrency":               {},
	"WaffoUnitPrice":              {},
	"WaffoMinTopUp":               {},
	"WaffoPayMethods":             {},
	"WaffoPancakeMerchantID":      {},
	"WaffoPancakePrivateKey":      {},
	"WaffoPancakeReturnURL":       {},
	"WaffoPancakeUnitPrice":       {},
	"WaffoPancakeMinTopUp":        {},
	"WaffoPancakeStoreID":         {},
	"WaffoPancakeProductID":       {},
	"QuotaForNewUser":             {},
	"QuotaForInviter":             {},
	"QuotaForInvitee":             {},

	// Group routing
	"GroupRatio":          {},
	"GroupGroupRatio":     {},
	"UserUsableGroups":    {},
	"AutoGroups":          {},
	"DefaultUseAutoGroup": {},
	"MaxTokenAutoGroups":  {},
	"group_ratio_setting.group_special_usable_group": {},

	// Business notices and console content
	"Notice":                                {},
	"Chats":                                 {},
	"console_setting.api_info":              {},
	"console_setting.api_info_enabled":      {},
	"console_setting.uptime_kuma_groups":    {},
	"console_setting.uptime_kuma_enabled":   {},
	"console_setting.announcements":         {},
	"console_setting.announcements_enabled": {},
	"console_setting.faq":                   {},
	"console_setting.faq_enabled":           {},

	// Module visibility
	"HeaderNavModules":    {},
	"SidebarModulesAdmin": {},
}

// tenantOptionKeyPrefixes names whole configuration namespaces owned by one
// tenant. Compliance confirmation stays platform-wide and is excluded below.
var tenantOptionKeyPrefixes = []string{
	"payment_setting.",
	"quota_setting.",
	"task_pricing_setting.",
}

// IsTenantOptionKey reports whether key is stored and applied per tenant.
func IsTenantOptionKey(key string) bool {
	if _, ok := tenantOptionKeys[key]; ok {
		return true
	}
	if strings.HasPrefix(key, "payment_setting.compliance_") {
		return false
	}
	for _, prefix := range tenantOptionKeyPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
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
// for the default tenant also refresh the legacy options store and the
// in-memory runtime, so unscoped interfaces and option reloads keep serving
// the same effective value during the migration.
func UpdateTenantOption(tenantID int, key, value string) error {
	if tenantID <= 0 || !IsTenantOptionKey(key) {
		return fmt.Errorf("invalid tenant option")
	}
	if err := validateTenantOption(key, value); err != nil {
		return err
	}
	if err := upsertTenantOptionRow(DB, tenantID, key, value); err != nil {
		return err
	}
	// The default tenant backs the unscoped legacy interfaces, so its values
	// also stay in the legacy store and the in-memory runtime.
	var target Tenant
	if err := DB.First(&target, tenantID).Error; err == nil && target.Slug == "default" {
		return saveOptionRow(key, value)
	}
	return nil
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
	if err := validateOptionValue(key, value); err != nil {
		return err
	}
	switch key {
	case "GroupRatio":
		return ratio_setting.CheckGroupRatio(value)
	case "ModelPrice", "ModelRatio", "CompletionRatio", "CacheRatio", "CreateCacheRatio",
		"ImageRatio", "AudioRatio", "AudioCompletionRatio", "TopupGroupRatio",
		"UserUsableGroups", "HeaderNavModules", "SidebarModulesAdmin",
		"group_ratio_setting.group_special_usable_group", "billing_setting.billing_mode":
		return validateJSONOptionShape(key, value, true)
	case "Chats", "AutoGroups", "PayMethods", "WaffoPayMethods", "console_setting.uptime_kuma_groups":
		return validateJSONOptionShape(key, value, false)
	case "console_setting.api_info":
		return console_setting.ValidateConsoleSettings(value, "ApiInfo")
	case "console_setting.announcements":
		return console_setting.ValidateConsoleSettings(value, "Announcements")
	case "console_setting.faq":
		return console_setting.ValidateConsoleSettings(value, "FAQ")
	case "billing_setting.billing_expr":
		expressions := make(map[string]string)
		if err := common.UnmarshalJsonStr(value, &expressions); err != nil {
			return common.NewMessage("Billing expressions must be a JSON object mapping models to expressions: {{error}}", map[string]any{"error": err.Error()})
		}
		return nil
	case billing_setting.PluginBillingExprOption:
		var expressions map[string]string
		if err := common.UnmarshalJsonStr(value, &expressions); err != nil || expressions == nil {
			return common.NewMessage("plugin billing expressions must be a JSON object")
		}
		for exprKey := range expressions {
			if _, _, valid := billing_setting.SplitPluginBillingExprKey(exprKey); !valid {
				return common.NewMessage("invalid plugin billing expression key: " + exprKey)
			}
		}
		return nil
	}
	return nil
}

// validateJSONOptionShape rejects a value whose JSON type does not match the
// configuration field, so a bad save cannot silently disable a tenant's setting.
func validateJSONOptionShape(key, value string, wantObject bool) error {
	var parsed any
	if err := common.Unmarshal([]byte(value), &parsed); err != nil {
		return common.NewMessage("{{key}} contains invalid JSON: {{error}}", map[string]any{"key": key, "error": err.Error()})
	}
	_, isObject := parsed.(map[string]any)
	if isObject != wantObject {
		shape := "a JSON array"
		if wantObject {
			shape = "a JSON object"
		}
		return common.NewMessage("{{key}} must be {{shape}}", map[string]any{"key": key, "shape": shape})
	}
	return nil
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
