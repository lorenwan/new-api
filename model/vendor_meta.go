package model

import (
	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

// Vendor 用于存储供应商信息，供模型引用
// Name 唯一，用于在模型中关联
// Icon 采用 @lobehub/icons 的图标名，前端可直接渲染
// Status 预留字段，1 表示启用
// 本表同样遵循 3NF 设计范式

type Vendor struct {
	ModelCount  int64          `json:"model_count" gorm:"-"`
	Version     string         `json:"version,omitempty" gorm:"-"`
	Id          int            `json:"id"`
	TenantID    int            `json:"tenant_id,omitempty" gorm:"not null;default:0;uniqueIndex:uk_tenant_vendor_name_delete_at,priority:1"`
	Name        string         `json:"name" gorm:"size:128;not null;uniqueIndex:uk_tenant_vendor_name_delete_at,priority:2"`
	Description string         `json:"description,omitempty" gorm:"type:text"`
	Icon        string         `json:"icon,omitempty" gorm:"type:varchar(128)"`
	Status      int            `json:"status" gorm:"default:1"`
	CreatedTime int64          `json:"created_time" gorm:"bigint"`
	UpdatedTime int64          `json:"updated_time" gorm:"bigint"`
	DeletedAt   gorm.DeletedAt `json:"-" gorm:"index;uniqueIndex:uk_tenant_vendor_name_delete_at,priority:3"`
}

// Insert 创建新的供应商记录
func (v *Vendor) Insert() error {
	v.Id = 0
	var isDefault bool
	err := metadataTransaction(func(tx *gorm.DB) error {
		v.TenantID = resolveEffectiveTenantID(tx, v.TenantID)
		_, isDefault = resolveTenantFilterTarget(tx, v.TenantID)
		if err := validateVendorMetadata(tx, v); err != nil {
			return err
		}
		now := common.GetTimestamp()
		v.CreatedTime, v.UpdatedTime, v.Status = now, now, 1
		return tx.Create(v).Error
	})
	if err == nil {
		v.Version = VendorRecordVersion(v)
		if isDefault {
			RefreshPricing()
		}
	}
	return err
}

// IsVendorNameDuplicated 检查供应商名称是否重复（排除自身 ID）
func IsVendorNameDuplicated(id int, name string) (bool, error) {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return IsVendorNameDuplicatedForTenant(tenantID, isDefault, id, name)
}

func IsVendorNameDuplicatedForTenant(tenantID int, isDefault bool, id int, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	var cnt int64
	err := applyTenantFilter(DB.Model(&Vendor{}), "", tenantID, isDefault).Where("name = ? AND id <> ?", name, id).Count(&cnt).Error
	return cnt > 0, err
}

// Update 更新供应商记录
func (v *Vendor) Update() error {
	var isDefault bool
	err := metadataTransaction(func(tx *gorm.DB) error {
		var saved Vendor
		if err := tx.First(&saved, v.Id).Error; err != nil {
			return err
		}
		v.TenantID = saved.TenantID
		_, isDefault = resolveTenantFilterTarget(tx, saved.TenantID)
		if v.Version != "" && v.Version != VendorRecordVersion(&saved) {
			return ErrVendorConflict
		}
		if err := validateVendorMetadata(tx, v); err != nil {
			return err
		}
		v.CreatedTime, v.Status, v.UpdatedTime = saved.CreatedTime, saved.Status, common.GetTimestamp()
		return tx.Model(&Vendor{}).Where("id = ?", v.Id).Updates(map[string]any{"name": v.Name, "description": v.Description, "icon": v.Icon, "updated_time": v.UpdatedTime}).Error
	})
	if err == nil {
		v.Version = VendorRecordVersion(v)
		if isDefault {
			RefreshPricing()
		}
	}
	return err
}

// Delete rejects referenced vendors rather than leaving orphaned model records.
func (v *Vendor) Delete() error {
	tenantID, isDefault := resolveTenantFilterTarget(DB, v.TenantID)
	return DeleteVendorsForTenant(tenantID, isDefault, []int{v.Id})
}

// GetVendorByID 根据 ID 获取供应商
func GetVendorByID(id int) (*Vendor, error) {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return GetVendorByIDForTenant(tenantID, isDefault, id)
}

func GetVendorByIDForTenant(tenantID int, isDefault bool, id int) (*Vendor, error) {
	var v Vendor
	err := applyTenantFilter(DB, "", tenantID, isDefault).First(&v, id).Error
	if err != nil {
		return nil, err
	}
	if err := applyTenantFilter(DB.Model(&Model{}), "", tenantID, isDefault).Where("vendor_id = ?", id).Count(&v.ModelCount).Error; err != nil {
		return nil, err
	}
	v.Version = VendorRecordVersion(&v)
	return &v, nil
}

// GetAllVendors 获取全部供应商（分页）
func GetAllVendors(offset int, limit int) ([]*Vendor, error) {
	vendors, _, err := SearchVendors("", offset, limit)
	return vendors, err
}

func GetAllVendorsForTenant(tenantID int, isDefault bool, offset int, limit int) ([]*Vendor, error) {
	vendors, _, err := SearchVendorsForTenant(tenantID, isDefault, "", offset, limit)
	return vendors, err
}

// SearchVendors filters persisted vendor records and counts actual model assignments.
func SearchVendors(keyword string, offset, limit int, association ...string) ([]*Vendor, int64, error) {
	tenantID, isDefault := resolveTenantFilterTarget(DB, 0)
	return SearchVendorsForTenant(tenantID, isDefault, keyword, offset, limit, association...)
}

func SearchVendorsForTenant(tenantID int, isDefault bool, keyword string, offset, limit int, association ...string) ([]*Vendor, int64, error) {
	db := applyTenantFilter(DB.Model(&Vendor{}), "", tenantID, isDefault)
	if keyword != "" {
		like := "%" + keyword + "%"
		db = db.Where("(name LIKE ? OR description LIKE ?)", like, like)
	}
	if len(association) > 0 {
		references := applyTenantFilter(DB.Model(&Model{}), "models", tenantID, isDefault).Select("1").Where("models.vendor_id = vendors.id")
		switch association[0] {
		case "linked":
			db = db.Where("EXISTS (?)", references)
		case "unlinked":
			db = db.Where("NOT EXISTS (?)", references)
		}
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var vendors []*Vendor
	if err := db.Offset(offset).Limit(limit).Order("id DESC").Find(&vendors).Error; err != nil {
		return nil, 0, err
	}
	counts, err := GetVendorModelCountsForTenant(tenantID, isDefault)
	if err != nil {
		return nil, 0, err
	}
	for _, vendor := range vendors {
		vendor.ModelCount = counts[int64(vendor.Id)]
		vendor.Version = VendorRecordVersion(vendor)
	}
	return vendors, total, nil
}
