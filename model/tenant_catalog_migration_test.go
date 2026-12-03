package model

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func openIsolatedCatalogTestDB(t *testing.T, dialect string) *gorm.DB {
	t.Helper()
	suffix := fmt.Sprintf("mt_cat_%d", time.Now().UnixNano())
	switch dialect {
	case "sqlite":
		db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", suffix)), &gorm.Config{})
		require.NoError(t, err)
		var ver string
		require.NoError(t, db.Raw("SELECT sqlite_version()").Scan(&ver).Error)
		t.Logf("sqlite version: %s", ver)
		return db
	case "mysql":
		dsn := strings.TrimSpace(os.Getenv("TEST_MYSQL_DSN"))
		if dsn == "" {
			t.Skip("TEST_MYSQL_DSN is not configured")
		}
		adminDB, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
		require.NoError(t, err)
		var ver string
		require.NoError(t, adminDB.Raw("SELECT version()").Scan(&ver).Error)
		t.Logf("mysql version: %s", ver)
		require.NoError(t, adminDB.Exec("CREATE DATABASE `"+suffix+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci").Error)
		t.Cleanup(func() {
			_ = adminDB.Exec("DROP DATABASE IF EXISTS `" + suffix + "`").Error
		})
		dbIdx := strings.Index(dsn, "/")
		qIdx := strings.Index(dsn[dbIdx+1:], "?")
		var targetDSN string
		if qIdx >= 0 {
			targetDSN = dsn[:dbIdx+1] + suffix + dsn[dbIdx+1+qIdx:]
		} else {
			targetDSN = dsn[:dbIdx+1] + suffix
		}
		db, err := gorm.Open(mysql.Open(targetDSN), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	case "postgres":
		dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
		if dsn == "" {
			t.Skip("TEST_POSTGRES_DSN is not configured")
		}
		adminDB, err := gorm.Open(postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true}), &gorm.Config{})
		require.NoError(t, err)
		var ver string
		require.NoError(t, adminDB.Raw("SHOW server_version").Scan(&ver).Error)
		t.Logf("postgres version: %s", ver)
		require.NoError(t, adminDB.Exec(`CREATE DATABASE "`+suffix+`"`).Error)
		t.Cleanup(func() {
			_, _ = adminDB.DB()
			_ = adminDB.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = ? AND pid <> pg_backend_pid()`, suffix).Error
			_ = adminDB.Exec(`DROP DATABASE IF EXISTS "` + suffix + `"`).Error
		})
		// Replace database path cleanly in DSN URL.
		qIdx := strings.Index(dsn, "?")
		basePart := dsn
		queryPart := ""
		if qIdx >= 0 {
			basePart = dsn[:qIdx]
			queryPart = dsn[qIdx:]
		}
		lastSlash := strings.LastIndex(basePart, "/")
		targetDSN := basePart[:lastSlash+1] + suffix + queryPart
		db, err := gorm.Open(postgres.New(postgres.Config{DSN: targetDSN, PreferSimpleProtocol: true}), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	default:
		t.Fatalf("unknown dialect: %s", dialect)
		return nil
	}
}

func runCatalogSchemaMigrationPass(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	recorder := &migrationSQLRecorder{}
	migDB := db.Session(&gorm.Session{Logger: recorder})
	require.NoError(t, migratePrefillGroupUniqueness(migDB))
	require.NoError(t, migrateTenantCatalogSchemas(migDB))
	require.NoError(t, migDB.AutoMigrate(&Tenant{}, &Channel{}, &Ability{}, &Model{}, &Vendor{}, &PrefillGroup{}, &SystemTask{}))
	return recorder.schemaMutations()
}

func assertCatalogMultiTenantWrites(t *testing.T, db *gorm.DB) {
	t.Helper()
	assert.True(t, db.Migrator().HasIndex(&Vendor{}, "uk_tenant_vendor_name_delete_at"))
	assert.True(t, db.Migrator().HasIndex(&Model{}, "uk_tenant_model_name_delete_at"))
	assert.True(t, db.Migrator().HasIndex(&PrefillGroup{}, "uk_tenant_prefill_name"))

	// Verify two tenants can insert same-named vendor, model, prefill group and matching abilities.
	for _, tid := range []int{1, 2} {
		require.NoError(t, db.Create(&Vendor{TenantID: tid, Name: "SharedVendor", Status: 1}).Error)
		require.NoError(t, db.Create(&Model{TenantID: tid, ModelName: "shared-model", Status: 1, SyncOfficial: 1}).Error)
		require.NoError(t, db.Create(&PrefillGroup{TenantID: tid, Name: "shared-prefill", Type: "model", Items: JSONValue(`["shared-model"]`)}).Error)
		require.NoError(t, db.Create(&Ability{TenantID: tid, Group: "default", Model: "shared-model", ChannelId: 901, Enabled: true}).Error)
	}
	// Duplicate active prefill group and duplicate ability PK in same tenant must fail at DB level.
	err := db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&PrefillGroup{TenantID: 2, Name: "shared-prefill", Type: "model", Items: JSONValue(`[]`)}).Error
	})
	require.Error(t, err)
	err = db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&Ability{TenantID: 2, Group: "default", Model: "shared-model", ChannelId: 901, Enabled: true}).Error
	})
	require.Error(t, err)

	// Duplicate soft-deleted rows with matching DeletedAt must still be rejected per tenant by uk_tenant_*_delete_at.
	deletedAt := gorm.DeletedAt{Time: time.Unix(1700000000, 0).UTC(), Valid: true}
	require.NoError(t, db.Create(&Vendor{TenantID: 2, Name: "DeletedVendor", Status: 1, DeletedAt: deletedAt}).Error)
	err = db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&Vendor{TenantID: 2, Name: "DeletedVendor", Status: 1, DeletedAt: deletedAt}).Error
	})
	require.Error(t, err)
	require.NoError(t, db.Create(&Model{TenantID: 2, ModelName: "deleted-model", Status: 1, DeletedAt: deletedAt}).Error)
	err = db.Transaction(func(tx *gorm.DB) error {
		return tx.Create(&Model{TenantID: 2, ModelName: "deleted-model", Status: 1, DeletedAt: deletedAt}).Error
	})
	require.Error(t, err)
}

func TestTenantCatalogMigrationThreeDatabaseMatrix(t *testing.T) {
	dialects := []string{"sqlite", "mysql", "postgres"}
	for _, dialect := range dialects {
		t.Run(dialect+"/fresh", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			_ = runCatalogSchemaMigrationPass(t, db)
			mutations := runCatalogSchemaMigrationPass(t, db)
			assert.Empty(t, mutations, "second migration pass on fresh %s DB must emit zero DDL", dialect)
			assertCatalogMultiTenantWrites(t, db)
		})

		t.Run(dialect+"/upgrade_from_rc52", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			// Create exact v1.0.0-rc.52 legacy schemas (no tenant_id column, old PK & global unique constraints/indexes) + historic rows.
			type legacyVendor struct {
				Id          int            `gorm:"primaryKey"`
				Name        string         `gorm:"size:128;not null;uniqueIndex:uk_vendor_name_delete_at,priority:1"`
				Description string         `gorm:"type:text"`
				Icon        string         `gorm:"type:varchar(128)"`
				Status      int            `gorm:"default:1"`
				CreatedTime int64          `gorm:"bigint"`
				UpdatedTime int64          `gorm:"bigint"`
				DeletedAt   gorm.DeletedAt `gorm:"index;uniqueIndex:uk_vendor_name_delete_at,priority:2"`
			}
			type legacyModel struct {
				Id           int            `gorm:"primaryKey"`
				ModelName    string         `gorm:"size:128;not null;uniqueIndex:uk_model_name_delete_at,priority:1"`
				Description  string         `gorm:"type:text"`
				Icon         string         `gorm:"type:varchar(128)"`
				Tags         string         `gorm:"type:varchar(255)"`
				VendorID     int            `gorm:"index"`
				Endpoints    string         `gorm:"type:text"`
				Status       int            `gorm:"default:1"`
				SyncOfficial int            `gorm:"default:1"`
				CreatedTime  int64          `gorm:"bigint"`
				UpdatedTime  int64          `gorm:"bigint"`
				DeletedAt    gorm.DeletedAt `gorm:"index;uniqueIndex:uk_model_name_delete_at,priority:2"`
				NameRule     int            `gorm:"default:0"`
			}
			type legacyPrefillGroup struct {
				Id          int            `gorm:"primaryKey"`
				Name        string         `gorm:"size:64;not null;uniqueIndex:uk_prefill_name,where:deleted_at IS NULL"`
				Type        string         `gorm:"size:32;index;not null"`
				Items       JSONValue      `gorm:"type:json"`
				Description string         `gorm:"type:varchar(255)"`
				CreatedTime int64          `gorm:"bigint"`
				UpdatedTime int64          `gorm:"bigint"`
				DeletedAt   gorm.DeletedAt `gorm:"index"`
			}
			type legacyAbility struct {
				Group     string `gorm:"type:varchar(64);primaryKey;autoIncrement:false"`
				Model     string `gorm:"type:varchar(255);primaryKey;autoIncrement:false"`
				ChannelId int    `gorm:"primaryKey;autoIncrement:false;index"`
				Enabled   bool
				Priority  *int64  `gorm:"bigint;default:0;index"`
				Weight    uint    `gorm:"default:0;index"`
				Tag       *string `gorm:"index"`
			}
			type legacyChannel struct {
				Id     int    `gorm:"primaryKey"`
				Type   int    `gorm:"default:0"`
				Key    string `gorm:"not null"`
				Status int    `gorm:"default:1"`
				Name   string `gorm:"index"`
				Models string
				Group  string `gorm:"type:varchar(64);default:'default'"`
			}

			require.NoError(t, db.Table("vendors").AutoMigrate(&legacyVendor{}))
			require.NoError(t, db.Table("models").AutoMigrate(&legacyModel{}))
			require.NoError(t, db.Table("prefill_groups").AutoMigrate(&legacyPrefillGroup{}))
			require.NoError(t, db.Table("abilities").AutoMigrate(&legacyAbility{}))
			require.NoError(t, db.Table("channels").AutoMigrate(&legacyChannel{}))

			require.NoError(t, db.Table("vendors").Create(&legacyVendor{Name: "LegacyVendor", Status: 1}).Error)
			require.NoError(t, db.Table("models").Create(&legacyModel{ModelName: "legacy-model", Status: 1, SyncOfficial: 1}).Error)
			require.NoError(t, db.Table("prefill_groups").Create(&legacyPrefillGroup{Name: "legacy-pf", Type: "model", Items: JSONValue(`["legacy-model"]`)}).Error)
			require.NoError(t, db.Table("channels").Create(&legacyChannel{Type: 1, Key: "sk-legacy", Status: 1, Name: "legacy-ch", Models: "legacy-model", Group: "default"}).Error)
			require.NoError(t, db.Table("abilities").Create(&legacyAbility{Group: "default", Model: "legacy-model", ChannelId: 1, Enabled: true}).Error)

			_ = runCatalogSchemaMigrationPass(t, db)
			mutations := runCatalogSchemaMigrationPass(t, db)
			assert.Empty(t, mutations, "second migration pass after %s upgrade must emit zero DDL", dialect)

			// Existing legacy rows stay preserved with tenant_id=0 and default tenant visibility.
			var v Vendor
			require.NoError(t, db.Where("name = ?", "LegacyVendor").First(&v).Error)
			assert.Equal(t, 0, v.TenantID)
			var m Model
			require.NoError(t, db.Where("model_name = ?", "legacy-model").First(&m).Error)
			assert.Equal(t, 0, m.TenantID)
			var pf PrefillGroup
			require.NoError(t, db.Where("name = ?", "legacy-pf").First(&pf).Error)
			assert.Equal(t, 0, pf.TenantID)
			var ab Ability
			require.NoError(t, db.Where("model = ? AND channel_id = 1", "legacy-model").First(&ab).Error)
			assert.Equal(t, 0, ab.TenantID)

			// Tenant B (tenant_id=2) can insert same names as legacy tenant_id=0 rows!
			require.NoError(t, db.Create(&Vendor{TenantID: 2, Name: "LegacyVendor", Status: 1}).Error)
			require.NoError(t, db.Create(&Model{TenantID: 2, ModelName: "legacy-model", Status: 1, SyncOfficial: 1}).Error)
			require.NoError(t, db.Create(&PrefillGroup{TenantID: 2, Name: "legacy-pf", Type: "model", Items: JSONValue(`[]`)}).Error)
			require.NoError(t, db.Create(&Ability{TenantID: 2, Group: "default", Model: "legacy-model", ChannelId: 1, Enabled: true}).Error)
		})
	}
}

func TestTenantTokenMigrationThreeDatabaseMatrix(t *testing.T) {
	dialects := []string{"sqlite", "mysql", "postgres"}
	for _, dialect := range dialects {
		t.Run(dialect+"/fresh", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			recorder := &migrationSQLRecorder{}
			migDB := db.Session(&gorm.Session{Logger: recorder})
			require.NoError(t, migDB.AutoMigrate(&Tenant{}, &Token{}, &UserAccessToken{}))
			_ = recorder.schemaMutations()
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Tenant{}, &Token{}, &UserAccessToken{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate on fresh %s DB must emit zero DDL", dialect)
			assert.True(t, db.Migrator().HasIndex(&Token{}, "idx_token_tenant_user"))
			assert.True(t, db.Migrator().HasIndex(&UserAccessToken{}, "idx_user_access_token_user_tenant"))
		})

		t.Run(dialect+"/upgrade_from_rc52", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			type legacyToken struct {
				Id                 int            `json:"id"`
				UserId             int            `json:"user_id" gorm:"index"`
				Key                string         `json:"key" gorm:"type:varchar(128);uniqueIndex"`
				Status             int            `json:"status" gorm:"default:1"`
				Name               string         `json:"name" gorm:"index" `
				CreatedTime        int64          `json:"created_time" gorm:"bigint"`
				AccessedTime       int64          `json:"accessed_time" gorm:"bigint"`
				ExpiredTime        int64          `json:"expired_time" gorm:"bigint;default:-1"` // -1 means never expired
				RemainQuota        int            `json:"remain_quota" gorm:"default:0"`
				UnlimitedQuota     bool           `json:"unlimited_quota"`
				ModelLimitsEnabled bool           `json:"model_limits_enabled"`
				ModelLimits        string         `json:"model_limits" gorm:"type:text"`
				AllowIps           *string        `json:"allow_ips" gorm:"default:''"`
				UsedQuota          int            `json:"used_quota" gorm:"default:0"` // used quota
				Group              string         `json:"group" gorm:"default:''"`
				CrossGroupRetry    bool           `json:"cross_group_retry"` // 跨分组重试，仅auto分组有效
				AutoGroups         string         `json:"-" gorm:"type:text"`
				DeletedAt          gorm.DeletedAt `gorm:"index"`
				// 允许用此令牌查询所属用户的额度；新建令牌默认开启，已有令牌升级后保持关闭
				AllowUserQuotaQuery bool `json:"allow_user_quota_query"`
			}
			type legacyUserAccessToken struct {
				Id         int    `json:"id"`
				UserId     int    `json:"-" gorm:"index"`
				Name       string `json:"name" gorm:"type:varchar(64)"`
				TokenHash  string `json:"token_ref" gorm:"type:varchar(64);uniqueIndex"`
				TokenHint  string `json:"token_hint" gorm:"type:varchar(8)"`
				Scopes     string `json:"-" gorm:"type:varchar(2048)"`
				ExpiresAt  int64  `json:"expires_at" gorm:"type:bigint;index"`
				LastUsedAt int64  `json:"last_used_at" gorm:"type:bigint"`
				LastUsedIp string `json:"last_used_ip" gorm:"type:varchar(64)"`
				CreatedAt  int64  `json:"created_at" gorm:"type:bigint"`
			}
			require.NoError(t, db.Table("tokens").AutoMigrate(&legacyToken{}))
			require.NoError(t, db.Table("user_access_tokens").AutoMigrate(&legacyUserAccessToken{}))
			require.NoError(t, db.Table("tokens").Create(&legacyToken{UserId: 10, Key: "legacy-api-key-0123456789012345678901234567890123", Name: "legacy-key", Status: 1}).Error)
			require.NoError(t, db.Table("user_access_tokens").Create(&legacyUserAccessToken{UserId: 10, Name: "legacy-pat", TokenHash: "hash-legacy-pat", TokenHint: "pat1", Scopes: `["api_key:read"]`}).Error)

			require.NoError(t, db.AutoMigrate(&Tenant{}, &Token{}, &UserAccessToken{}))
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Tenant{}, &Token{}, &UserAccessToken{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate after %s upgrade must emit zero DDL", dialect)

			defTenant := Tenant{Slug: "default", Name: "Default", Status: 1}
			require.NoError(t, db.Create(&defTenant).Error)

			var storedToken Token
			require.NoError(t, db.Where("name = ?", "legacy-key").First(&storedToken).Error)
			assert.Equal(t, 0, storedToken.TenantID)
			assert.Equal(t, "legacy-api-key-0123456789012345678901234567890123", storedToken.Key)
			assert.True(t, db.Migrator().HasIndex(&Token{}, "idx_tokens_key"))
			var filteredTokens []Token
			require.NoError(t, applyTenantFilter(db.Model(&Token{}).Where("user_id = ?", 10), "", defTenant.ID, true).Find(&filteredTokens).Error)
			require.Len(t, filteredTokens, 1)
			var nonDefault []Token
			require.NoError(t, applyTenantFilter(db.Model(&Token{}).Where("user_id = ?", 10), "", defTenant.ID+1, false).Find(&nonDefault).Error)
			assert.Empty(t, nonDefault)

			var storedPAT UserAccessToken
			require.NoError(t, db.Where("token_hash = ?", "hash-legacy-pat").First(&storedPAT).Error)
			assert.Equal(t, 0, storedPAT.TenantID)
			assert.Equal(t, `["api_key:read"]`, storedPAT.Scopes)
			assert.True(t, db.Migrator().HasIndex(&UserAccessToken{}, "idx_user_access_tokens_token_hash"))
			resolvedTenant, isDefault, err := ResolveAccessTokenTenant(db, &storedPAT)
			require.NoError(t, err)
			assert.True(t, isDefault)
			assert.Equal(t, defTenant.ID, resolvedTenant.ID)
		})
	}
}

func TestTokenCachePreservesTenantID(t *testing.T) {
	useUserCacheMiniRedis(t)
	token := Token{
		Id:             42,
		TenantID:       7,
		UserId:         9,
		Key:            "cache-tenant-key-0123456789abcdef0123456789abcdef",
		Status:         1,
		Name:           "tenant-7-key",
		UnlimitedQuota: true,
		ExpiredTime:    -1,
	}
	res, err := cacheInitToken(token)
	require.NoError(t, err)
	assert.Equal(t, 1, res)

	cached, err := cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, 7, cached.TenantID)
	assert.Equal(t, token.UserId, cached.UserId)

	// Mutating TenantID in Redis without re-signing HMAC must fail verification.
	rdbKey := getTokenCacheKey(token.Key)
	require.NoError(t, common.RDB.HSet(t.Context(), rdbKey, "TenantID", 99).Err())
	_, err = cacheGetTokenByKey(token.Key)
	require.Error(t, err)
}

func TestTenantLogAndQuotaDataMigrationThreeDatabaseMatrix(t *testing.T) {
	dialects := []string{"sqlite", "mysql", "postgres"}
	for _, dialect := range dialects {
		t.Run(dialect+"/fresh", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			recorder := &migrationSQLRecorder{}
			migDB := db.Session(&gorm.Session{Logger: recorder})
			require.NoError(t, migDB.AutoMigrate(&Log{}, &QuotaData{}))
			_ = recorder.schemaMutations()
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Log{}, &QuotaData{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate on fresh %s DB must emit zero DDL", dialect)
			assert.True(t, db.Migrator().HasIndex(&Log{}, "idx_logs_tenant_created_at"))
			assert.True(t, db.Migrator().HasIndex(&QuotaData{}, "idx_quota_data_tenant_user"))
		})

		t.Run(dialect+"/upgrade_from_rc52", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			type legacyLog struct {
				Id                int    `json:"id" gorm:"index:idx_created_at_id,priority:2;index:idx_user_id_id,priority:2"`
				UserId            int    `json:"user_id" gorm:"index;index:idx_user_id_id,priority:1"`
				CreatedAt         int64  `json:"created_at" gorm:"bigint;index:idx_created_at_id,priority:1;index:idx_created_at_type"`
				Type              int    `json:"type" gorm:"index:idx_created_at_type"`
				Content           string `json:"content"`
				Username          string `json:"username" gorm:"index;index:index_username_model_name,priority:2;default:''"`
				TokenName         string `json:"token_name" gorm:"index;default:''"`
				ModelName         string `json:"model_name" gorm:"index;index:index_username_model_name,priority:1;default:''"`
				Quota             int    `json:"quota" gorm:"default:0"`
				PromptTokens      int    `json:"prompt_tokens" gorm:"default:0"`
				CompletionTokens  int    `json:"completion_tokens" gorm:"default:0"`
				UseTime           int    `json:"use_time" gorm:"default:0"`
				IsStream          bool   `json:"is_stream"`
				ChannelId         int    `json:"channel" gorm:"index"`
				TokenId           int    `json:"token_id" gorm:"default:0;index"`
				Group             string `json:"group" gorm:"index"`
				Ip                string `json:"ip" gorm:"index;default:''"`
				RequestId         string `json:"request_id,omitempty" gorm:"type:varchar(64);index:idx_logs_request_id;default:''"`
				UpstreamRequestId string `json:"upstream_request_id,omitempty" gorm:"type:varchar(128);index:idx_logs_upstream_request_id;default:''"`
				Other             string `json:"other"`
			}
			type legacyQuotaData struct {
				Id                  int    `json:"id"`
				UserID              int    `json:"user_id" gorm:"index"`
				Username            string `json:"username" gorm:"index:idx_qdt_model_user_name,priority:2;size:64;default:''"`
				ModelName           string `json:"model_name" gorm:"index:idx_qdt_model_user_name,priority:1;size:64;default:''"`
				CreatedAt           int64  `json:"created_at" gorm:"bigint;index:idx_qdt_created_at,priority:2"`
				UseGroup            string `json:"use_group" gorm:"index;size:64;default:''"`
				TokenID             int    `json:"token_id" gorm:"index;default:0"`
				ChannelID           int    `json:"channel_id" gorm:"index;default:0"`
				NodeName            string `json:"node_name" gorm:"index;size:64;default:''"`
				TokenUsed           int    `json:"token_used" gorm:"default:0"`
				Count               int    `json:"count" gorm:"default:0"`
				Quota               int    `json:"quota" gorm:"default:0"`
				CacheReadTokens     int64  `json:"cache_read_tokens" gorm:"default:0"`
				CacheCreationTokens int64  `json:"cache_creation_tokens" gorm:"default:0"`
			}
			require.NoError(t, db.Table("logs").AutoMigrate(&legacyLog{}))
			require.NoError(t, db.Table("quota_data").AutoMigrate(&legacyQuotaData{}))
			require.NoError(t, db.Table("logs").Create(&legacyLog{UserId: 1, CreatedAt: 1000, Type: LogTypeConsume, Content: "old", RequestId: "req-old"}).Error)
			require.NoError(t, db.Table("quota_data").Create(&legacyQuotaData{UserID: 1, Username: "u1", ModelName: "m1", CreatedAt: 3600, Quota: 10, Count: 1}).Error)

			require.NoError(t, db.AutoMigrate(&Log{}, &QuotaData{}))
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Log{}, &QuotaData{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate after %s upgrade must emit zero DDL", dialect)

			var migratedLog Log
			require.NoError(t, db.Where("request_id = ?", "req-old").First(&migratedLog).Error)
			assert.Equal(t, 0, migratedLog.TenantID)
			var migratedQuota QuotaData
			require.NoError(t, db.Where("user_id = ?", 1).First(&migratedQuota).Error)
			assert.Equal(t, 0, migratedQuota.TenantID)
		})
	}
}

func TestTenantPaymentMerchantAndTopUpMigrationThreeDatabaseMatrix(t *testing.T) {
	dialects := []string{"sqlite", "mysql", "postgres"}
	for _, dialect := range dialects {
		t.Run(dialect+"/fresh", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			recorder := &migrationSQLRecorder{}
			migDB := db.Session(&gorm.Session{Logger: recorder})
			require.NoError(t, migDB.AutoMigrate(&TenantPaymentMerchant{}, &TopUp{}))
			_ = recorder.schemaMutations()
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&TenantPaymentMerchant{}, &TopUp{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate on fresh %s DB must emit zero DDL", dialect)
			assert.True(t, db.Migrator().HasIndex(&TenantPaymentMerchant{}, "uk_tenant_payment_merchant_callback_ref"))
			assert.True(t, db.Migrator().HasIndex(&TenantPaymentMerchant{}, "idx_tenant_payment_merchants_lookup"))
			assert.True(t, db.Migrator().HasIndex(&TopUp{}, "idx_top_ups_tenant_user_create"))
			assert.True(t, db.Migrator().HasIndex(&TopUp{}, "idx_top_ups_tenant_create"))

			require.NoError(t, db.Create(&TenantPaymentMerchant{
				TenantID:    2,
				Provider:    PaymentProviderEpay,
				Environment: MerchantEnvLive,
				CallbackRef: "pm_dup_ref",
				Config:      "{}",
				Status:      MerchantStatusActive,
			}).Error)
			err := db.Create(&TenantPaymentMerchant{
				TenantID:    3,
				Provider:    PaymentProviderEpay,
				Environment: MerchantEnvLive,
				CallbackRef: "pm_dup_ref",
				Config:      "{}",
				Status:      MerchantStatusActive,
			}).Error
			require.Error(t, err, "duplicate callback_ref must be rejected on %s", dialect)
		})

		t.Run(dialect+"/upgrade_from_rc52", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			type legacyTopUp struct {
				Id              int     `json:"id"`
				UserId          int     `json:"user_id" gorm:"index"`
				Amount          int64   `json:"amount"`
				Money           float64 `json:"money"`
				TradeNo         string  `json:"trade_no" gorm:"unique;type:varchar(255);index"`
				PaymentMethod   string  `json:"payment_method" gorm:"type:varchar(50)"`
				PaymentProvider string  `json:"payment_provider" gorm:"type:varchar(50);default:''"`
				CreateTime      int64   `json:"create_time"`
				CompleteTime    int64   `json:"complete_time"`
				Status          string  `json:"status"`
			}
			require.NoError(t, db.Table("top_ups").AutoMigrate(&legacyTopUp{}))
			require.NoError(t, db.Table("top_ups").Create(&legacyTopUp{
				UserId:          10,
				Amount:          5,
				Money:           36.5,
				TradeNo:         "LEGACY_EPAY_001",
				PaymentMethod:   "alipay",
				PaymentProvider: PaymentProviderEpay,
				CreateTime:      1700000000,
				Status:          common.TopUpStatusPending,
			}).Error)

			require.NoError(t, db.AutoMigrate(&TenantPaymentMerchant{}, &TopUp{}))
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&TenantPaymentMerchant{}, &TopUp{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate after %s upgrade must emit zero DDL", dialect)

			var migrated TopUp
			require.NoError(t, db.Where("trade_no = ?", "LEGACY_EPAY_001").First(&migrated).Error)
			assert.Equal(t, 0, migrated.TenantID)
			assert.Equal(t, 0, migrated.PaymentMerchantID)
			assert.Equal(t, common.TopUpStatusPending, migrated.Status)

			err := db.Create(&TopUp{UserId: 11, Amount: 1, Money: 7.3, TradeNo: "LEGACY_EPAY_001", Status: common.TopUpStatusPending}).Error
			require.Error(t, err, "trade_no uniqueness must remain enforced on %s", dialect)
		})
	}
}

func TestTenantTaskMidjourneyAndSubscriptionOrderMigrationThreeDatabaseMatrix(t *testing.T) {
	dialects := []string{"sqlite", "mysql", "postgres"}
	for _, dialect := range dialects {
		t.Run(dialect+"/fresh", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			require.NoError(t, db.AutoMigrate(&Task{}, &Midjourney{}, &SubscriptionOrder{}))
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Task{}, &Midjourney{}, &SubscriptionOrder{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate on fresh %s DB must emit zero DDL", dialect)
			assert.True(t, db.Migrator().HasIndex(&Task{}, "idx_tasks_tenant_user_task"))
			assert.True(t, db.Migrator().HasIndex(&Task{}, "idx_tasks_tenant_submit"))
			assert.True(t, db.Migrator().HasIndex(&Midjourney{}, "idx_mj_tenant_user_mj"))
			assert.True(t, db.Migrator().HasIndex(&Midjourney{}, "idx_mj_tenant_submit"))
			assert.True(t, db.Migrator().HasColumn(&SubscriptionOrder{}, "payment_merchant_id"))
		})

		t.Run(dialect+"/upgrade_from_rc52", func(t *testing.T) {
			db := openIsolatedCatalogTestDB(t, dialect)
			type legacyTask struct {
				ID       int64  `gorm:"primary_key;AUTO_INCREMENT"`
				UserId   int    `gorm:"index"`
				TaskID   string `gorm:"type:varchar(50);index"`
				SubmitAt int64  `gorm:"index"`
				Status   string `gorm:"type:varchar(20);index"`
			}
			type legacyMidjourney struct {
				Id         int    `gorm:"primaryKey"`
				UserId     int    `gorm:"index"`
				MjId       string `gorm:"index"`
				SubmitTime int64  `gorm:"index"`
				Status     string `gorm:"type:varchar(20);index"`
			}
			type legacySubscriptionOrder struct {
				Id      int    `gorm:"primaryKey"`
				UserId  int    `gorm:"index"`
				PlanId  int    `gorm:"index"`
				TradeNo string `gorm:"unique;type:varchar(255)"`
				Status  string `gorm:"type:varchar(20)"`
			}
			require.NoError(t, db.Table("tasks").AutoMigrate(&legacyTask{}))
			require.NoError(t, db.Table("midjourneys").AutoMigrate(&legacyMidjourney{}))
			require.NoError(t, db.Table("subscription_orders").AutoMigrate(&legacySubscriptionOrder{}))
			require.NoError(t, db.Table("tasks").Create(&legacyTask{UserId: 10, TaskID: "legacy-task-1", SubmitAt: 1700000000, Status: "SUCCESS"}).Error)
			require.NoError(t, db.Table("midjourneys").Create(&legacyMidjourney{UserId: 10, MjId: "legacy-mj-1", SubmitTime: 1700000000, Status: "SUCCESS"}).Error)
			require.NoError(t, db.Table("subscription_orders").Create(&legacySubscriptionOrder{UserId: 10, PlanId: 1, TradeNo: "LEGACY_SUB_001", Status: "pending"}).Error)

			require.NoError(t, db.AutoMigrate(&Task{}, &Midjourney{}, &SubscriptionOrder{}))
			secondPass := db.Session(&gorm.Session{Logger: &migrationSQLRecorder{}})
			require.NoError(t, secondPass.AutoMigrate(&Task{}, &Midjourney{}, &SubscriptionOrder{}))
			assert.Empty(t, secondPass.Logger.(*migrationSQLRecorder).schemaMutations(), "second AutoMigrate after %s upgrade must emit zero DDL", dialect)

			var task Task
			require.NoError(t, db.Where("task_id = ?", "legacy-task-1").First(&task).Error)
			assert.Equal(t, 0, task.TenantID)

			var mj Midjourney
			require.NoError(t, db.Where("mj_id = ?", "legacy-mj-1").First(&mj).Error)
			assert.Equal(t, 0, mj.TenantID)

			var subOrder SubscriptionOrder
			require.NoError(t, db.Where("trade_no = ?", "LEGACY_SUB_001").First(&subOrder).Error)
			assert.Equal(t, 0, subOrder.TenantID)
			assert.Equal(t, 0, subOrder.PaymentMerchantID)
		})
	}
}
