package model

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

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
