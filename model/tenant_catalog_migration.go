package model

import (
	"fmt"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func migrateTenantCatalogSchemas(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("migrate tenant catalog schemas: database is nil")
	}
	if err := dropLegacyUniqueIndexOrConstraint(db, &Model{}, "uk_model_name_delete_at"); err != nil {
		return fmt.Errorf("drop legacy model unique index: %w", err)
	}
	if err := dropLegacyUniqueIndexOrConstraint(db, &Vendor{}, "uk_vendor_name_delete_at"); err != nil {
		return fmt.Errorf("drop legacy vendor unique index: %w", err)
	}
	if err := migrateAbilityPrimaryKey(db); err != nil {
		return fmt.Errorf("migrate abilities primary key: %w", err)
	}
	return nil
}

func dropLegacyUniqueIndexOrConstraint(db *gorm.DB, model any, indexName string) error {
	migrator := db.Migrator()
	if !migrator.HasTable(model) {
		return nil
	}
	if db.Dialector.Name() == "postgres" && migrator.HasConstraint(model, indexName) {
		if err := migrator.DropConstraint(model, indexName); err != nil {
			return err
		}
	}
	if migrator.HasIndex(model, indexName) {
		if err := migrator.DropIndex(model, indexName); err != nil {
			return err
		}
	}
	return nil
}

func migrateAbilityPrimaryKey(db *gorm.DB) error {
	if !db.Migrator().HasTable(&Ability{}) {
		return nil
	}
	switch db.Dialector.Name() {
	case "sqlite":
		return migrateAbilityPrimaryKeySQLite(db)
	case "mysql":
		return migrateAbilityPrimaryKeyMySQL(db)
	case "postgres":
		return migrateAbilityPrimaryKeyPostgres(db)
	default:
		return nil
	}
}

func migrateAbilityPrimaryKeySQLite(db *gorm.DB) error {
	var cols []struct {
		Name string `gorm:"column:name"`
		PK   int    `gorm:"column:pk"`
	}
	if err := db.Raw("PRAGMA table_info(`abilities`)").Scan(&cols).Error; err != nil {
		return err
	}
	hasTenantCol := false
	for _, col := range cols {
		if col.Name == "tenant_id" {
			hasTenantCol = true
			if col.PK > 0 {
				return nil
			}
		}
	}

	return db.Transaction(func(tx *gorm.DB) error {
		const legacyTable = "abilities_legacy_pk"
		if err := tx.Exec("DROP TABLE IF EXISTS `" + legacyTable + "`").Error; err != nil {
			return err
		}
		if err := tx.Exec("ALTER TABLE `abilities` RENAME TO `" + legacyTable + "`").Error; err != nil {
			return err
		}
		var legacyIndexes []string
		if err := tx.Raw(
			"SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = ? AND name NOT LIKE 'sqlite_autoindex_%'",
			legacyTable,
		).Scan(&legacyIndexes).Error; err != nil {
			return err
		}
		for _, idx := range legacyIndexes {
			if err := tx.Exec("DROP INDEX IF EXISTS ?", clause.Column{Name: idx}).Error; err != nil {
				return err
			}
		}
		if err := tx.Migrator().CreateTable(&Ability{}); err != nil {
			return err
		}
		tenantExpr := "0"
		if hasTenantCol {
			tenantExpr = "COALESCE(`tenant_id`, 0)"
		}
		insertSQL := fmt.Sprintf(
			"INSERT INTO `abilities` (`tenant_id`, `group`, `model`, `channel_id`, `enabled`, `priority`, `weight`, `tag`) "+
				"SELECT %s, `group`, `model`, `channel_id`, `enabled`, `priority`, `weight`, `tag` FROM `%s`",
			tenantExpr,
			legacyTable,
		)
		if err := tx.Exec(insertSQL).Error; err != nil {
			return err
		}
		return tx.Exec("DROP TABLE `" + legacyTable + "`").Error
	})
}

func migrateAbilityPrimaryKeyMySQL(db *gorm.DB) error {
	var pkCols []string
	if err := db.Raw(`
SELECT COLUMN_NAME
FROM information_schema.STATISTICS
WHERE TABLE_SCHEMA = DATABASE()
  AND TABLE_NAME = 'abilities'
  AND INDEX_NAME = 'PRIMARY'`).Scan(&pkCols).Error; err != nil {
		return err
	}
	if slices.Contains(pkCols, "tenant_id") {
		return nil
	}
	if !db.Migrator().HasColumn(&Ability{}, "TenantID") {
		if err := db.Exec("ALTER TABLE `abilities` ADD COLUMN `tenant_id` bigint NOT NULL DEFAULT 0").Error; err != nil {
			return err
		}
	}
	if len(pkCols) > 0 {
		return db.Exec("ALTER TABLE `abilities` DROP PRIMARY KEY, ADD PRIMARY KEY (`tenant_id`, `group`, `model`, `channel_id`)").Error
	}
	return db.Exec("ALTER TABLE `abilities` ADD PRIMARY KEY (`tenant_id`, `group`, `model`, `channel_id`)").Error
}

func migrateAbilityPrimaryKeyPostgres(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if !tx.Migrator().HasTable(&Ability{}) {
			return nil
		}
		if err := tx.Exec("LOCK TABLE ? IN ACCESS EXCLUSIVE MODE", clause.Table{Name: "abilities"}).Error; err != nil {
			return err
		}
		var pkRows []struct {
			ConstraintName string `gorm:"column:conname"`
			ColumnName     string `gorm:"column:attname"`
		}
		if err := tx.Raw(`
SELECT c.conname, a.attname
FROM pg_catalog.pg_constraint AS c
JOIN pg_catalog.pg_attribute AS a
  ON a.attrelid = c.conrelid
 AND a.attnum = ANY(c.conkey)
WHERE c.conrelid = to_regclass('abilities')
  AND c.contype = 'p'`).Scan(&pkRows).Error; err != nil {
			return err
		}
		var pkName string
		for _, row := range pkRows {
			pkName = row.ConstraintName
			if row.ColumnName == "tenant_id" {
				return nil
			}
		}
		if !tx.Migrator().HasColumn(&Ability{}, "TenantID") {
			if err := tx.Migrator().AddColumn(&Ability{}, "TenantID"); err != nil {
				return err
			}
		}
		if pkName != "" {
			return tx.Exec(
				"ALTER TABLE ? DROP CONSTRAINT ?, ADD PRIMARY KEY (?, ?, ?, ?)",
				clause.Table{Name: "abilities"},
				clause.Column{Name: pkName},
				clause.Column{Name: "tenant_id"},
				clause.Column{Name: "group"},
				clause.Column{Name: "model"},
				clause.Column{Name: "channel_id"},
			).Error
		}
		return tx.Exec(
			"ALTER TABLE ? ADD PRIMARY KEY (?, ?, ?, ?)",
			clause.Table{Name: "abilities"},
			clause.Column{Name: "tenant_id"},
			clause.Column{Name: "group"},
			clause.Column{Name: "model"},
			clause.Column{Name: "channel_id"},
		).Error
	})
}
