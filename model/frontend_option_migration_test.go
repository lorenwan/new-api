package model

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func useFrontendOptionMigrationDB(t *testing.T) *gorm.DB {
	t.Helper()
	previousDB := DB
	previousType := common.MainDatabaseType()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Option{}))
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() {
		DB = previousDB
		common.SetMainDatabaseType(previousType)
	})
	return db
}

func requireOptionValue(t *testing.T, db *gorm.DB, key string) string {
	t.Helper()
	var option Option
	require.NoError(t, db.Where(&Option{Key: key}).First(&option).Error)
	return option.Value
}

func requireOptionMissing(t *testing.T, db *gorm.DB, key string) {
	t.Helper()
	var option Option
	assert.ErrorIs(t, db.Where(&Option{Key: key}).First(&option).Error, gorm.ErrRecordNotFound)
}

func TestMigrateRetiredFrontendOptionsMigratesValidValuesIdempotently(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	legacy := []Option{
		{Key: retiredThemeOptionKey, Value: "classic"},
		{Key: "ApiInfo", Value: `[{"url":"https://api.example.com","route":"primary","description":"API","color":"blue"}]`},
		{Key: "Announcements", Value: `[{"content":"maintenance","publishDate":"2026-07-20T00:00:00Z","type":"warning"}]`},
		{Key: "FAQ", Value: `[{"title":"Question","content":"Answer"}]`},
		{Key: "UptimeKumaUrl", Value: "https://status.example.com"},
		{Key: "UptimeKumaSlug", Value: "status"},
	}
	require.NoError(t, db.Create(&legacy).Error)

	require.NoError(t, MigrateRetiredFrontendOptions())
	assert.Equal(t, "default", requireOptionValue(t, db, retiredThemeOptionKey))
	assert.JSONEq(t, legacy[1].Value, requireOptionValue(t, db, "console_setting.api_info"))
	assert.Equal(t, legacy[2].Value, requireOptionValue(t, db, "console_setting.announcements"))
	assert.JSONEq(t, `[{"question":"Question","answer":"Answer"}]`, requireOptionValue(t, db, "console_setting.faq"))
	assert.JSONEq(t, `[{
		"id":1,"categoryName":"old","url":"https://status.example.com","slug":"status","description":""
	}]`, requireOptionValue(t, db, "console_setting.uptime_kuma_groups"))
	for _, key := range []string{"ApiInfo", "Announcements", "FAQ", "UptimeKumaUrl", "UptimeKumaSlug"} {
		requireOptionMissing(t, db, key)
	}

	before, err := AllOption()
	require.NoError(t, err)
	require.NoError(t, MigrateRetiredFrontendOptions())
	after, err := AllOption()
	require.NoError(t, err)
	assert.ElementsMatch(t, before, after)
}

func TestLegacyConsoleListMigrationCapsAPIInfoAndFAQ(t *testing.T) {
	apiInfo := make([]map[string]any, 51)
	faq := make([]map[string]any, 51)
	for i := range apiInfo {
		apiInfo[i] = map[string]any{
			"url":         fmt.Sprintf("https://api-%d.example.com", i),
			"route":       fmt.Sprintf("route-%d", i),
			"description": "API",
			"color":       "blue",
		}
		faq[i] = map[string]any{"title": fmt.Sprintf("Question %d", i), "content": "Answer"}
	}
	apiBytes, err := common.Marshal(apiInfo)
	require.NoError(t, err)
	faqBytes, err := common.Marshal(faq)
	require.NoError(t, err)

	migratedAPI, err := transformLegacyAPIInfo(string(apiBytes))
	require.NoError(t, err)
	migratedFAQ, err := transformLegacyFAQ(string(faqBytes))
	require.NoError(t, err)
	var apiResult []map[string]any
	require.NoError(t, common.UnmarshalJsonStr(migratedAPI, &apiResult))
	var faqResult []map[string]any
	require.NoError(t, common.UnmarshalJsonStr(migratedFAQ, &faqResult))
	assert.Len(t, apiResult, 50)
	assert.Len(t, faqResult, 50)
}

func TestMigrateRetiredFrontendOptionsPreservesMalformedValuesAndContinues(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	legacy := []Option{
		{Key: "ApiInfo", Value: `{invalid`},
		{Key: "FAQ", Value: `[{"question":"Question","answer":"Answer"}]`},
		{Key: "UptimeKumaUrl", Value: "https://status.example.com"},
	}
	require.NoError(t, db.Create(&legacy).Error)

	require.NoError(t, MigrateRetiredFrontendOptions())
	assert.Equal(t, `{invalid`, requireOptionValue(t, db, "ApiInfo"))
	requireOptionMissing(t, db, "console_setting.api_info")
	requireOptionMissing(t, db, "FAQ")
	assert.JSONEq(t, legacy[1].Value, requireOptionValue(t, db, "console_setting.faq"))
	assert.Equal(t, "https://status.example.com", requireOptionValue(t, db, "UptimeKumaUrl"))
	requireOptionMissing(t, db, "console_setting.uptime_kuma_groups")
}

func TestMigrateRetiredFrontendOptionsPreservesMixedInvalidFAQ(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	legacyFAQ := `[{"question":"Valid question","answer":"Valid answer"},{"question":"Missing answer"}]`
	require.NoError(t, db.Create(&Option{Key: "FAQ", Value: legacyFAQ}).Error)

	require.NoError(t, MigrateRetiredFrontendOptions())
	assert.Equal(t, legacyFAQ, requireOptionValue(t, db, "FAQ"))
	requireOptionMissing(t, db, "console_setting.faq")
}

func TestMigrateRetiredFrontendOptionsKeepsAuthoritativeTargets(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	options := []Option{
		{Key: "ApiInfo", Value: `{invalid`},
		{Key: "console_setting.api_info", Value: `[{"url":"https://new.example.com"}]`},
		{Key: "UptimeKumaUrl", Value: "https://old.example.com"},
		{Key: "UptimeKumaSlug", Value: "old"},
		{Key: "console_setting.uptime_kuma_groups", Value: `[{"url":"https://new.example.com"}]`},
	}
	require.NoError(t, db.Create(&options).Error)

	require.NoError(t, MigrateRetiredFrontendOptions())
	assert.Equal(t, options[1].Value, requireOptionValue(t, db, "console_setting.api_info"))
	assert.Equal(t, options[4].Value, requireOptionValue(t, db, "console_setting.uptime_kuma_groups"))
	for _, key := range []string{"ApiInfo", "UptimeKumaUrl", "UptimeKumaSlug"} {
		requireOptionMissing(t, db, key)
	}
}

func TestMigrateRetiredFrontendOptionsKeepsEmptyAuthoritativeTargets(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	options := []Option{
		{Key: "ApiInfo", Value: `[{"url":"https://old.example.com"}]`},
		{Key: "console_setting.api_info", Value: ""},
		{Key: "UptimeKumaUrl", Value: "https://old.example.com"},
		{Key: "UptimeKumaSlug", Value: "old"},
		{Key: "console_setting.uptime_kuma_groups", Value: ""},
	}
	require.NoError(t, db.Create(&options).Error)

	require.NoError(t, MigrateRetiredFrontendOptions())
	assert.Empty(t, requireOptionValue(t, db, "console_setting.api_info"))
	assert.Empty(t, requireOptionValue(t, db, "console_setting.uptime_kuma_groups"))
	for _, key := range []string{"ApiInfo", "UptimeKumaUrl", "UptimeKumaSlug"} {
		requireOptionMissing(t, db, key)
	}
}

func TestRetiredThemeOptionIsPersistedButNotPublished(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	previousMap := common.OptionMap
	t.Cleanup(func() { common.OptionMap = previousMap })
	common.OptionMap = map[string]string{}

	require.NoError(t, UpdateOption(retiredThemeOptionKey, "default"))
	assert.Equal(t, "default", requireOptionValue(t, db, retiredThemeOptionKey))
	_, published := common.OptionMap[retiredThemeOptionKey]
	assert.False(t, published)
}
func TestTenantOptionsAreIsolated(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	oldDB := DB
	DB = db
	t.Cleanup(func() { DB = oldDB })
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	require.NoError(t, db.Create(&Tenant{Slug: "a", Name: "A", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&Tenant{Slug: "b", Name: "B", Status: common.UserStatusEnabled}).Error)

	values, err := TenantOptions(1)
	require.NoError(t, err)
	assert.Equal(t, "", values["Notice"])
	require.NoError(t, UpdateTenantOption(1, "Notice", "A"))
	require.NoError(t, UpdateTenantOption(2, "Notice", "B"))
	values, err = TenantOptions(1)
	require.NoError(t, err)
	assert.Equal(t, "A", values["Notice"])
	values, err = TenantOptions(2)
	require.NoError(t, err)
	assert.Equal(t, "B", values["Notice"])
	require.NoError(t, UpdateTenantOption(1, "Notice", ""))
	values, err = TenantOptions(1)
	require.NoError(t, err)
	assert.Equal(t, "", values["Notice"])
	assert.Error(t, UpdateTenantOption(1, "SystemName", "wrong scope"))
}

func TestDefaultTenantOptionBackfillPreservesChanges(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	tenant := Tenant{Slug: "default", Name: "Default", Status: 1}
	require.NoError(t, db.Create(&tenant).Error)
	require.NoError(t, db.Create(&Option{Key: "Notice", Value: "legacy"}).Error)
	require.NoError(t, backfillDefaultTenantOptions(db))
	var option TenantOption
	require.NoError(t, db.First(&option, "tenant_id = ? AND key = ?", tenant.ID, "Notice").Error)
	assert.Equal(t, "legacy", option.Value)
	require.NoError(t, db.Model(&option).Update("value", "changed").Error)
	require.NoError(t, backfillDefaultTenantOptions(db))
	require.NoError(t, db.First(&option, "tenant_id = ? AND key = ?", tenant.ID, "Notice").Error)
	assert.Equal(t, "changed", option.Value)
}

// Only keys whose business paths already read per-tenant values are
// tenant-classified: public notice/chat/console content and module visibility.
// Pricing and group-routing keys now belong to tenant options; merchant and
// platform keys stay platform-scoped until their dedicated tickets wire reads.
func TestTenantOptionClassificationMatchesSettingsDomains(t *testing.T) {
	for _, key := range []string{
		"Notice", "Chats",
		"console_setting.api_info", "console_setting.api_info_enabled",
		"console_setting.uptime_kuma_enabled",
		"console_setting.announcements", "console_setting.announcements_enabled",
		"console_setting.faq", "console_setting.faq_enabled",
		"HeaderNavModules", "SidebarModulesAdmin",
		"ModelPrice", "ModelRatio", "CompletionRatio", "CacheRatio", "CreateCacheRatio",
		"ImageRatio", "AudioRatio", "AudioCompletionRatio",
		"billing_setting.billing_expr", "billing_setting.billing_mode", "billing_setting.plugin_billing_expr",
		"GroupRatio", "GroupGroupRatio", "UserUsableGroups", "AutoGroups",
		"MaxTokenAutoGroups", "DefaultUseAutoGroup", "group_ratio_setting.group_special_usable_group",
		"PayAddress", "EpayId", "EpayKey", "CustomCallbackAddress",
		"Price", "MinTopUp", "PayMethods", "TopUpLink", "TopupGroupRatio",
		"payment_setting.epay_sign_type", "payment_setting.epay_merchant_private_key",
		"payment_setting.epay_platform_public_key", "payment_setting.amount_options", "payment_setting.amount_discount",
		"StripeApiSecret", "StripeWebhookSecret", "StripePriceId", "StripeUnitPrice", "StripeMinTopUp", "StripePromotionCodesEnabled",
		"CreemApiKey", "CreemProducts", "CreemTestMode", "CreemWebhookSecret",
		"WaffoEnabled", "WaffoApiKey", "WaffoPrivateKey", "WaffoPublicCert", "WaffoSandboxPublicCert",
		"WaffoSandboxApiKey", "WaffoSandboxPrivateKey", "WaffoSandbox", "WaffoMerchantId",
		"WaffoNotifyUrl", "WaffoReturnUrl", "WaffoCurrency", "WaffoUnitPrice", "WaffoMinTopUp", "WaffoPayMethods",
		"WaffoPancakeMerchantID", "WaffoPancakePrivateKey", "WaffoPancakeReturnURL", "WaffoPancakeUnitPrice",
		"WaffoPancakeMinTopUp", "WaffoPancakeStoreID", "WaffoPancakeProductID",
	} {
		assert.True(t, IsTenantOptionKey(key), key)
	}
	for _, key := range []string{
		"RegisterEnabled", "TurnstileSecretKey", "USDExchangeRate", "QuotaForNewUser",
		"tool_price_setting.prices",
		"console_setting.uptime_kuma_groups",
		"quota_setting.pre_consume_multiplier",
		"SystemName", "Logo", "ServerAddress", "PasswordLoginEnabled",
		"GitHubClientId", "SMTPServer", "QuotaPerUnit", "RetryTimes",
		"payment_setting.compliance_confirmed", "log_setting.max_range_days",
		"performance_setting.batch_size",
	} {
		assert.False(t, IsTenantOptionKey(key), key)
	}
}

func TestNewTenantUsesProgramDefaultsAndExplicitZeroStays(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &TenantOption{}))
	defaultTenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	fresh := Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&fresh).Error)
	require.NoError(t, db.Create(&Option{Key: "Notice", Value: "legacy"}).Error)
	require.NoError(t, db.Create(&Option{Key: "HeaderNavModules", Value: `{"home":false}`}).Error)
	require.NoError(t, backfillDefaultTenantOptions(db))

	previousMap := common.OptionMap
	t.Cleanup(func() { common.OptionMap = previousMap })
	common.OptionMap = map[string]string{
		"Notice":           "",
		"HeaderNavModules": `{"home":true}`,
	}
	CaptureTenantOptionDefaults()

	values, err := TenantOptions(fresh.ID)
	require.NoError(t, err)
	assert.Equal(t, "", values["Notice"])
	assert.JSONEq(t, `{"home":true}`, values["HeaderNavModules"])
	values, err = TenantOptions(defaultTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, "legacy", values["Notice"])
	assert.JSONEq(t, `{"home":false}`, values["HeaderNavModules"])

	// A stored explicit value keeps the tenant off the program default, and an
	// explicitly emptied value stays distinguishable from a missing one.
	require.NoError(t, UpdateTenantOption(fresh.ID, "Notice", ""))
	require.NoError(t, UpdateTenantOption(fresh.ID, "HeaderNavModules", `{}`))
	values, err = TenantOptions(fresh.ID)
	require.NoError(t, err)
	assert.Equal(t, "", values["Notice"])
	assert.JSONEq(t, `{}`, values["HeaderNavModules"])
	values, err = TenantOptions(defaultTenant.ID)
	require.NoError(t, err)
	assert.Equal(t, "legacy", values["Notice"])
	assert.JSONEq(t, `{"home":false}`, values["HeaderNavModules"])
}

func TestDefaultTenantBackfillCopiesConsoleContentSettings(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &TenantOption{}))
	tenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&tenant).Error)
	require.NoError(t, db.Create(&Option{Key: "ModelRatio", Value: `{"gpt-4o":1}`}).Error)
	require.NoError(t, db.Create(&Option{Key: "StripeApiSecret", Value: "sk_live_platform"}).Error)
	require.NoError(t, db.Create(&Option{Key: "WaffoApiKey", Value: "wk_live_platform"}).Error)
	require.NoError(t, db.Create(&Option{Key: "RegisterEnabled", Value: "true"}).Error)
	require.NoError(t, db.Create(&Option{Key: "EpayId", Value: "merchant"}).Error)
	require.NoError(t, db.Create(&Option{Key: "HeaderNavModules", Value: `{"home":true}`}).Error)
	require.NoError(t, db.Create(&Option{Key: "console_setting.faq", Value: `[{"title":"q","content":"a"}]`}).Error)
	require.NoError(t, db.Create(&Option{Key: "SystemName", Value: "Platform Name"}).Error)

	require.NoError(t, backfillDefaultTenantOptions(db))
	var rows []TenantOption
	require.NoError(t, db.Where("tenant_id = ?", tenant.ID).Find(&rows).Error)
	got := map[string]string{}
	for _, row := range rows {
		got[row.Key] = row.Value
	}
	assert.JSONEq(t, `{"gpt-4o":1}`, got["ModelRatio"])
	assert.Equal(t, "sk_live_platform", got["StripeApiSecret"])
	assert.Equal(t, "wk_live_platform", got["WaffoApiKey"])
	assert.Equal(t, "merchant", got["EpayId"])
	assert.NotContains(t, got, "RegisterEnabled")
	assert.JSONEq(t, `{"home":true}`, got["HeaderNavModules"])
	assert.JSONEq(t, `[{"title":"q","content":"a"}]`, got["console_setting.faq"])
	assert.NotContains(t, got, "SystemName")
	assert.NotContains(t, got, "Notice")
}

func TestDefaultTenantOptionWriteKeepsLegacyRuntimeInStep(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}, &SystemTask{}))
	tenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&tenant).Error)
	other := Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&other).Error)
	previousMap := common.OptionMap
	t.Cleanup(func() { common.OptionMap = previousMap })
	common.OptionMap = map[string]string{}

	require.NoError(t, UpdateTenantOption(tenant.ID, "Notice", "default value"))
	assert.Equal(t, "default value", common.OptionMap["Notice"])
	require.NoError(t, UpdateTenantOption(other.ID, "Notice", "acme value"))
	assert.Equal(t, "default value", common.OptionMap["Notice"])
	assert.Equal(t, "default value", requireOptionValue(t, db, "Notice"))
}

// The default tenant backs the legacy options store, so a save must commit the
// tenant row and the legacy row together or leave both stores untouched.
func TestDefaultTenantOptionWriteStaysConsistentOnLegacyWriteFailure(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	defaultTenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	other := Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&other).Error)

	require.NoError(t, UpdateTenantOption(defaultTenant.ID, "Notice", "first"))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:fail_legacy_option_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "options" {
			tx.AddError(errors.New("legacy options store unavailable"))
		}
	}))

	err := UpdateTenantOption(defaultTenant.ID, "Notice", "second")
	require.Error(t, err)
	assert.Equal(t, "first", requireOptionValue(t, db, "Notice"))
	var row TenantOption
	require.NoError(t, db.Where("tenant_id = ? AND key = ?", defaultTenant.ID, "Notice").First(&row).Error)
	assert.Equal(t, "first", row.Value)

	// A tenant without a legacy mirror is unaffected by the failing callback.
	require.NoError(t, UpdateTenantOption(other.ID, "Notice", "acme"))
	require.NoError(t, db.Callback().Update().Remove("test:fail_legacy_option_update"))
	var otherRow TenantOption
	require.NoError(t, db.Where("tenant_id = ? AND key = ?", other.ID, "Notice").First(&otherRow).Error)
	assert.Equal(t, "acme", otherRow.Value)
	assert.Equal(t, "first", requireOptionValue(t, db, "Notice"))
}

// Concurrent saves of one default-tenant setting always leave the tenant row
// and the legacy row carrying the same committed value.
func TestDefaultTenantOptionConcurrentWritesConverge(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	defaultTenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = UpdateDefaultTenantOption("Notice", fmt.Sprintf("value-%d", i))
		}(i)
	}
	wg.Wait()

	legacy := requireOptionValue(t, db, "Notice")
	require.Contains(t, legacy, "value-")
	var row TenantOption
	require.NoError(t, db.Where("tenant_id = ? AND key = ?", defaultTenant.ID, "Notice").First(&row).Error)
	assert.Equal(t, legacy, row.Value)
}

// Two concurrent default-tenant saves commit in order, but their post-commit
// runtime refreshes can run in the opposite order. The publish must converge
// on the last committed value: a late refresh of the first commit may not
// revert the in-process runtime to the older value.
func TestDefaultTenantOptionPublishConvergesOnLastCommittedValue(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	defaultTenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	previousMap := common.OptionMap
	t.Cleanup(func() { common.OptionMap = previousMap })
	common.OptionMap = map[string]string{}

	require.NoError(t, UpdateTenantOption(defaultTenant.ID, "Notice", "first"))
	require.NoError(t, UpdateTenantOption(defaultTenant.ID, "Notice", "second"))
	require.Equal(t, "second", common.OptionMap["Notice"])

	// The first committer's refresh runs after the second commit landed —
	// exactly the interleaving two concurrent saves can produce.
	require.NoError(t, publishDefaultTenantOption("Notice"))
	assert.Equal(t, "second", common.OptionMap["Notice"], "the runtime must end on the last committed value")
}

// A background reload reads its snapshot before a concurrent save commits, but
// applies the snapshot after the save published — the same interleaving the
// periodic SyncOptions and a save can produce. The reload's apply step must
// publish the committed value like the save path does, so the runtime ends on
// the newer committed value instead of the reload's stale snapshot.
func TestDefaultTenantOptionReloadPublishesLastCommittedValue(t *testing.T) {
	readFailure := errors.New("committed tenant option unavailable")
	for _, tc := range []struct {
		name    string
		readErr error
	}{
		{name: "uses the latest commit"},
		{name: "preserves runtime and retries after a failed read", readErr: readFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := useFrontendOptionMigrationDB(t)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}, &SystemTask{}))
			defaultTenant := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&defaultTenant).Error)
			previousMap := common.OptionMap
			t.Cleanup(func() { common.OptionMap = previousMap })
			common.OptionMap = map[string]string{}

			require.NoError(t, UpdateTenantOption(defaultTenant.ID, "Notice", "first"))
			require.NoError(t, db.Create(&Option{Key: "About", Value: "about page"}).Error)

			var interleaved bool
			var failNextRead bool
			require.NoError(t, db.Callback().Query().After("gorm:after_query").Register("test:interleave_tenant_save", func(tx *gorm.DB) {
				if interleaved || tx.Statement.Table != "options" {
					return
				}
				interleaved = true
				// The reload read "first". The save publishes "second" before the reload applies.
				require.NoError(t, UpdateTenantOption(defaultTenant.ID, "Notice", "second"))
				failNextRead = tc.readErr != nil
			}))
			t.Cleanup(func() {
				require.NoError(t, db.Callback().Query().Remove("test:interleave_tenant_save"))
			})
			require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:fail_committed_tenant_read", func(tx *gorm.DB) {
				if _, single := tx.Statement.Dest.(*Option); single && tx.Statement.Table == "options" && failNextRead {
					failNextRead = false
					tx.AddError(tc.readErr)
				}
			}))
			t.Cleanup(func() {
				require.NoError(t, db.Callback().Query().Remove("test:fail_committed_tenant_read"))
			})

			err = LoadOptionsFromDatabase()
			assert.ErrorIs(t, err, tc.readErr)
			assert.Equal(t, "second", common.OptionMap["Notice"], "the reload must not revert the runtime to its stale snapshot")
			assert.Equal(t, "about page", common.OptionMap["About"], "platform options keep publishing through the reload")
			assert.Equal(t, "second", requireOptionValue(t, db, "Notice"))
			var row TenantOption
			require.NoError(t, db.Where("tenant_id = ? AND key = ?", defaultTenant.ID, "Notice").First(&row).Error)
			assert.Equal(t, "second", row.Value)

			if tc.readErr != nil {
				require.NoError(t, LoadOptionsFromDatabase())
				assert.Equal(t, "second", common.OptionMap["Notice"])
			}
		})
	}
}

// The JSON shape validation rejects numbers, booleans and null where the
// configuration field expects an array, and arrays where it expects an object.
func TestTenantOptionArrayValidationRejectsScalarPayloads(t *testing.T) {
	db := useFrontendOptionMigrationDB(t)
	require.NoError(t, db.AutoMigrate(&Tenant{}, &Option{}, &TenantOption{}))
	other := Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&other).Error)

	for _, tc := range []struct{ key, value string }{
		{"Chats", "123"},
		{"Chats", "true"},
		{"Chats", "null"},
		{"Chats", `"text"`},
		{"HeaderNavModules", "[]"},
		{"HeaderNavModules", "123"},
		{"HeaderNavModules", "null"},
	} {
		assert.Error(t, UpdateTenantOption(other.ID, tc.key, tc.value), tc.key+"="+tc.value)
	}
	var count int64
	require.NoError(t, db.Model(&TenantOption{}).Where("tenant_id = ?", other.ID).Count(&count).Error)
	assert.Zero(t, count)

	require.NoError(t, UpdateTenantOption(other.ID, "Chats", `[]`))
	require.NoError(t, UpdateTenantOption(other.ID, "HeaderNavModules", `{"home":true}`))
}
