package model

import (
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

// Tenant is an organization that owns gateway resources.
type Tenant struct {
	ID        int       `json:"id" gorm:"primaryKey"`
	Slug      string    `json:"slug" gorm:"size:64;uniqueIndex;not null"`
	Name      string    `json:"name" gorm:"size:255;not null"`
	Status    int       `json:"status" gorm:"not null"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const TenantMembershipRemoved = 3

type TenantMembership struct {
	TenantID  int       `json:"tenant_id" gorm:"primaryKey;index:idx_tenant_member_group,priority:1;index:idx_user_tenant_status,priority:3"`
	UserID    int       `json:"user_id" gorm:"primaryKey;index:idx_user_tenant_status,priority:1"`
	Role      int       `json:"role" gorm:"not null"`
	Group     string    `json:"group" gorm:"size:64;index:idx_tenant_member_group,priority:2"`
	Status    int       `json:"membership_status" gorm:"not null;index:idx_user_tenant_status,priority:2"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TenantUserAccount struct {
	TenantID          int    `gorm:"primaryKey"`
	UserID            int    `gorm:"primaryKey"`
	Quota             int    `gorm:"type:bigint;default:0"`
	UsedQuota         int    `gorm:"type:bigint;default:0"`
	RequestCount      int    `gorm:"default:0"`
	BillingPreference string `gorm:"type:varchar(32);default:''"`
	AffCount          int    `gorm:"default:0"`
	AffQuota          int    `gorm:"type:bigint;default:0"`
	AffHistoryQuota   int    `gorm:"type:bigint;default:0"`
	InviterID         int    `gorm:"default:0"`
}

func createDefaultTenantAccount(tx *gorm.DB, user *User) error {
	var tenant Tenant
	if err := tx.Where("slug = ?", "default").First(&tenant).Error; err != nil {
		return err
	}
	membership := TenantMembership{TenantID: tenant.ID, UserID: user.Id, Role: user.Role, Group: user.Group, Status: common.UserStatusEnabled}
	if err := tx.Create(&membership).Error; err != nil {
		return err
	}
	pref := ""
	if user.Setting != "" {
		pref = common.NormalizeBillingPreference(user.GetSetting().BillingPreference)
	}
	account := TenantUserAccount{
		TenantID:          tenant.ID,
		UserID:            user.Id,
		Quota:             user.Quota,
		UsedQuota:         user.UsedQuota,
		RequestCount:      user.RequestCount,
		BillingPreference: pref,
		AffCount:          user.AffCount,
		AffQuota:          user.AffQuota,
		AffHistoryQuota:   user.AffHistoryQuota,
		InviterID:         user.InviterId,
	}
	return tx.Create(&account).Error
}

// CreateUserInDefaultTenant stores a prepared bootstrap user and its membership together.
func CreateUserInDefaultTenant(user *User) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(user).Error; err != nil {
			return err
		}
		return createDefaultTenantAccount(tx, user)
	})
}

// RemoveTenantMemberWithTx closes the membership and revokes only its model API keys.
func RemoveTenantMemberWithTx(tx *gorm.DB, tenantID, userID int) error {
	var tenant Tenant
	if err := tx.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return err
	}
	var membership TenantMembership
	if err := lockForUpdate(tx).Where("tenant_id = ? AND user_id = ?", tenantID, userID).First(&membership).Error; err != nil {
		return err
	}
	tokens := tx.Model(&Token{}).Where("user_id = ?", userID)
	if tenant.Slug == "default" {
		// Until historic keys are assigned by the operator, only the default
		// tenant can own a key without an explicit tenant ID.
		tokens = tokens.Where("(tenant_id = ? OR tenant_id = ? OR tenant_id IS NULL)", tenantID, 0)
	} else {
		tokens = tokens.Where("tenant_id = ?", tenantID)
	}
	var revoked []Token
	if err := tokens.Session(&gorm.Session{}).Select("id", commonKeyCol).Find(&revoked).Error; err != nil {
		return err
	}
	if err := invalidateTokensCache(revoked); err != nil {
		return err
	}
	if err := tokens.Delete(&Token{}).Error; err != nil {
		return err
	}
	return tx.Model(&membership).Update("status", TenantMembershipRemoved).Error
}

func applyTenantFilter(query *gorm.DB, table string, tenantID int, isDefault bool) *gorm.DB {
	col := "tenant_id"
	if table != "" {
		col = table + ".tenant_id"
	}
	if isDefault {
		return query.Where("("+col+" = ? OR "+col+" = 0)", tenantID)
	}
	return query.Where(col+" = ?", tenantID)
}

func matchesTenantID(recordTenantID, targetTenantID int, isDefault bool) bool {
	return recordTenantID == targetTenantID || (isDefault && recordTenantID == 0)
}

func resolveEffectiveTenantID(db *gorm.DB, tenantID int) int {
	if tenantID > 0 {
		return tenantID
	}
	if db == nil {
		db = DB
	}
	if db == nil {
		return 0
	}
	if defID, err := defaultTenantID(db); err == nil && defID > 0 {
		return defID
	}
	return 0
}

func ResolveTenantFilterTarget(db *gorm.DB, tenantID int) (int, bool) {
	return resolveTenantFilterTarget(db, tenantID)
}

func resolveTenantFilterTarget(db *gorm.DB, tenantID int) (int, bool) {
	if db == nil {
		db = DB
	}
	if db == nil {
		return max(tenantID, 0), tenantID <= 0
	}
	defID, err := defaultTenantID(db)
	if tenantID <= 0 {
		if err == nil && defID > 0 {
			return defID, true
		}
		return 0, true
	}
	return tenantID, err == nil && tenantID == defID
}

// TenantQueryScope carries the server-resolved tenant boundary into reports.
// A zero value is reserved for trusted legacy callers without a tenant filter.
type TenantQueryScope struct {
	TenantID  int
	IsDefault bool
}

func (s TenantQueryScope) Apply(query *gorm.DB, table string) *gorm.DB {
	if s.TenantID <= 0 && !s.IsDefault {
		return query
	}
	return applyTenantFilter(query, table, s.TenantID, s.IsDefault)
}

func (s TenantQueryScope) Matches(tenantID int) bool {
	return (s.TenantID <= 0 && !s.IsDefault) || matchesTenantID(tenantID, s.TenantID, s.IsDefault)
}

func reportingScope(scopes []TenantQueryScope) TenantQueryScope {
	if len(scopes) == 0 {
		return TenantQueryScope{}
	}
	return scopes[0]
}
