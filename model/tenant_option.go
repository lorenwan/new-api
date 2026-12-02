package model

import (
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TenantOption stores a tenant-owned value independently of platform options.
type TenantOption struct {
	TenantID int    `gorm:"primaryKey"`
	Key      string `gorm:"primaryKey;size:191"`
	Value    string `gorm:"type:text"`
}

// TenantOptions reads a fresh snapshot, so separate instances observe committed updates.
func TenantOptions(tenantID int) (map[string]string, error) {
	values := map[string]string{"Notice": ""}
	var options []TenantOption
	if err := DB.Where("tenant_id = ?", tenantID).Find(&options).Error; err != nil {
		return nil, err
	}
	for _, option := range options {
		if _, ok := values[option.Key]; ok {
			values[option.Key] = option.Value
		}
	}
	return values, nil
}

func UpdateTenantOption(tenantID int, key, value string) error {
	if tenantID <= 0 || key != "Notice" {
		return fmt.Errorf("invalid tenant option")
	}
	return DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "tenant_id"}, {Name: "key"}}, DoUpdates: clause.AssignmentColumns([]string{"value"})}).Create(&TenantOption{TenantID: tenantID, Key: key, Value: value}).Error
}

func backfillDefaultTenantOptions(db *gorm.DB) error {
	var tenant Tenant
	if err := db.Where("slug = ?", "default").First(&tenant).Error; err != nil {
		return err
	}
	var option Option
	err := db.Where(&Option{Key: "Notice"}).First(&option).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return err
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&TenantOption{TenantID: tenant.ID, Key: "Notice", Value: option.Value}).Error
}
