package model

import (
	"errors"
	"fmt"

	"github.com/QuantumNous/new-api/common"
	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// EnsureTenantUserAccountWithTx locks and returns the tenant wallet row for
// (tenantID, userID), creating it from the legacy user row for the default
// tenant or zeroed for other tenants.
func EnsureTenantUserAccountWithTx(tx *gorm.DB, tenantID, userID int) (*TenantUserAccount, error) {
	if tenantID <= 0 || userID <= 0 {
		return nil, ErrInvalidUserQuotaAdjustment
	}
	var account TenantUserAccount
	err := lockForUpdate(tx).Where("tenant_id = ? AND user_id = ?", tenantID, userID).First(&account).Error
	if err == nil {
		return &account, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	var tenant Tenant
	if err := tx.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return nil, err
	}

	seed := TenantUserAccount{TenantID: tenantID, UserID: userID}
	if tenant.Slug == "default" {
		var user User
		if err := tx.First(&user, userID).Error; err != nil {
			return nil, err
		}
		seed.Quota = user.Quota
		seed.UsedQuota = user.UsedQuota
		seed.RequestCount = user.RequestCount
		seed.AffCount = user.AffCount
		seed.AffQuota = user.AffQuota
		seed.AffHistoryQuota = user.AffHistoryQuota
		seed.InviterID = user.InviterId
		if user.Setting != "" {
			seed.BillingPreference = common.NormalizeBillingPreference(user.GetSetting().BillingPreference)
		}
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&seed).Error; err != nil {
		return nil, err
	}
	if err := lockForUpdate(tx).Where("tenant_id = ? AND user_id = ?", tenantID, userID).First(&account).Error; err != nil {
		return nil, err
	}
	return &account, nil
}

// GetTenantUserAccount returns the authoritative wallet balances for one user
// inside a tenant. Until tenant relay billing is migrated, the default tenant
// keeps reading the legacy users row when present.
func GetTenantUserAccount(tenantID, userID int) (*TenantUserAccount, error) {
	if tenantID <= 0 || userID <= 0 {
		return nil, fmt.Errorf("invalid tenant or user id")
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return nil, err
	}
	var account TenantUserAccount
	err := DB.Where("tenant_id = ? AND user_id = ?", tenantID, userID).First(&account).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if tenant.Slug == "default" {
		var user User
		if userErr := DB.Select("id", "quota", "used_quota", "request_count", "aff_count", "aff_quota", "aff_history", "inviter_id", "setting").First(&user, userID).Error; userErr != nil {
			return nil, userErr
		}
		pref := account.BillingPreference
		if pref == "" && user.Setting != "" {
			pref = user.GetSetting().BillingPreference
		}
		return &TenantUserAccount{
			TenantID:          tenantID,
			UserID:            userID,
			Quota:             user.Quota,
			UsedQuota:         user.UsedQuota,
			RequestCount:      user.RequestCount,
			BillingPreference: common.NormalizeBillingPreference(pref),
			AffCount:          user.AffCount,
			AffQuota:          user.AffQuota,
			AffHistoryQuota:   user.AffHistoryQuota,
			InviterID:         user.InviterId,
		}, nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	return &account, nil
}

// GetTenantUserBillingPreference returns the normalized billing preference for
// the user inside tenantID, defaulting to subscription_first when unset.
func GetTenantUserBillingPreference(tenantID, userID int) (string, error) {
	if tenantID <= 0 || userID <= 0 {
		return "", fmt.Errorf("invalid tenant or user id")
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return "", err
	}
	var account TenantUserAccount
	err := DB.Where("tenant_id = ? AND user_id = ?", tenantID, userID).First(&account).Error
	if err == nil && account.BillingPreference != "" {
		return common.NormalizeBillingPreference(account.BillingPreference), nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}
	if tenant.Slug == "default" {
		setting, err := GetUserSetting(userID, false)
		if err != nil {
			return "", err
		}
		return common.NormalizeBillingPreference(setting.BillingPreference), nil
	}
	return common.NormalizeBillingPreference(""), nil
}

// UpdateTenantUserBillingPreference persists the normalized billing preference
// for the user inside tenantID. Default-tenant updates also keep users.setting
// aligned for unscoped legacy readers.
func UpdateTenantUserBillingPreference(tenantID, userID int, pref string) error {
	if tenantID <= 0 || userID <= 0 {
		return fmt.Errorf("invalid tenant or user id")
	}
	normalized := common.NormalizeBillingPreference(pref)
	var isDefault bool
	err := DB.Transaction(func(tx *gorm.DB) error {
		var tenant Tenant
		if err := tx.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
			return err
		}
		isDefault = tenant.Slug == "default"
		if _, err := EnsureTenantUserAccountWithTx(tx, tenantID, userID); err != nil {
			return err
		}
		if err := tx.Model(&TenantUserAccount{}).Where("tenant_id = ? AND user_id = ?", tenantID, userID).Update("billing_preference", normalized).Error; err != nil {
			return err
		}
		if !isDefault {
			return nil
		}
		var user User
		if err := lockForUpdate(tx).Select("id", "setting").First(&user, userID).Error; err != nil {
			return err
		}
		userSetting := user.GetSetting()
		userSetting.BillingPreference = normalized
		settingBytes, err := common.Marshal(userSetting)
		if err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", userID).Update("setting", string(settingBytes)).Error
	})
	if err != nil {
		return err
	}
	if isDefault {
		if err := PublishUserAuthCache(userID); err != nil {
			common.SysLog(common.LogText("failed to publish user auth cache after billing preference update: %s", err.Error()))
		}
	}
	return nil
}

// IncreaseTenantUserQuota atomically credits quota to the user's wallet inside
// tenantID while enforcing MaxWalletQuota.
func IncreaseTenantUserQuota(tenantID, userID int, quota int, db bool) error {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if err := common.ValidateWalletQuota(quota); err != nil {
		return err
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return err
	}
	if tenant.Slug == "default" && !db && common.BatchUpdateEnabled {
		return IncreaseUserQuota(userID, quota, false)
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		return creditTenantWallet(tx, tenantID, userID, quota, tenant.Slug == "default")
	})
	if err != nil {
		return err
	}
	if tenant.Slug == "default" {
		gopool.Go(func() {
			if err := cacheIncrUserQuota(userID, int64(quota)); err != nil {
				common.SysLog(common.LogText("failed to increase user quota: %s", err.Error()))
			}
		})
	}
	return nil
}

// creditTenantWallet credits a wallet inside the same transaction as its business record.
func creditTenantWallet(tx *gorm.DB, tenantID, userID, quota int, isDefault bool) error {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if err := common.ValidateWalletQuota(quota); err != nil {
		return err
	}
	if _, err := EnsureTenantUserAccountWithTx(tx, tenantID, userID); err != nil {
		return err
	}
	if isDefault {
		var user User
		if err := lockForUpdate(tx).Select("id", "quota").First(&user, userID).Error; err != nil {
			return err
		}
		if user.Quota > common.MaxWalletQuota-quota {
			return ErrWalletQuotaLimitExceeded
		}
		after := user.Quota + quota
		if err := tx.Model(&User{}).Where("id = ?", userID).Update("quota", after).Error; err != nil {
			return err
		}
		return tx.Model(&TenantUserAccount{}).Where("tenant_id = ? AND user_id = ?", tenantID, userID).Update("quota", after).Error
	}
	result := tx.Model(&TenantUserAccount{}).
		Where("tenant_id = ? AND user_id = ? AND quota <= ?", tenantID, userID, common.MaxWalletQuota-quota).
		Update("quota", gorm.Expr("quota + ?", quota))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrWalletQuotaLimitExceeded
	}
	return nil
}

// TryReserveTenantAccountQuota atomically reserves quota in a tenant account
// only when its current balance covers the charge.
func TryReserveTenantAccountQuota(tenantID, userID, quota int) (bool, error) {
	if err := common.ValidateWalletQuota(quota); err != nil {
		return false, err
	}
	result := DB.Model(&TenantUserAccount{}).
		Where("tenant_id = ? AND user_id = ? AND quota >= ?", tenantID, userID, quota).
		Update("quota", gorm.Expr("quota - ?", quota))
	return result.RowsAffected == 1, result.Error
}

// DecreaseTenantUserQuota atomically deducts quota from the user's wallet
// inside tenantID.
func DecreaseTenantUserQuota(tenantID, userID int, quota int, db bool) error {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return err
	}
	if tenant.Slug == "default" && !db && common.BatchUpdateEnabled {
		return DecreaseUserQuota(userID, quota, false)
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		if _, err := EnsureTenantUserAccountWithTx(tx, tenantID, userID); err != nil {
			return err
		}
		if tenant.Slug == "default" {
			var user User
			if err := lockForUpdate(tx).Select("id", "quota").First(&user, userID).Error; err != nil {
				return err
			}
			after := user.Quota - quota
			if err := tx.Model(&User{}).Where("id = ?", userID).Update("quota", after).Error; err != nil {
				return err
			}
			return tx.Model(&TenantUserAccount{}).Where("tenant_id = ? AND user_id = ?", tenantID, userID).Update("quota", after).Error
		}
		return tx.Model(&TenantUserAccount{}).
			Where("tenant_id = ? AND user_id = ?", tenantID, userID).
			Update("quota", gorm.Expr("quota - ?", quota)).Error
	})
	if err != nil {
		return err
	}
	if tenant.Slug == "default" {
		gopool.Go(func() {
			if err := cacheDecrUserQuota(userID, int64(quota)); err != nil {
				common.SysLog(common.LogText("failed to decrease user quota: %s", err.Error()))
			}
		})
	}
	return nil
}

// DeltaUpdateTenantUserQuota applies a signed quota delta inside tenantID.
func DeltaUpdateTenantUserQuota(tenantID, userID int, delta int) error {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		return IncreaseTenantUserQuota(tenantID, userID, delta, false)
	}
	return DecreaseTenantUserQuota(tenantID, userID, -delta, false)
}

// UpdateTenantUserUsedQuotaAndRequestCount increments accumulated usage and
// request count for the user inside tenantID.
func UpdateTenantUserUsedQuotaAndRequestCount(tenantID, userID int, quota int) {
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		common.SysLog(common.LogText("failed to resolve tenant %d for usage update: %s", tenantID, err.Error()))
		return
	}
	if tenant.Slug == "default" {
		UpdateUserUsedQuotaAndRequestCount(userID, quota)
		return
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if _, err := EnsureTenantUserAccountWithTx(tx, tenantID, userID); err != nil {
			return err
		}
		return tx.Model(&TenantUserAccount{}).
			Where("tenant_id = ? AND user_id = ?", tenantID, userID).
			Updates(map[string]any{
				"used_quota":    gorm.Expr("used_quota + ?", quota),
				"request_count": gorm.Expr("request_count + ?", 1),
			}).Error
	}); err != nil {
		common.SysLog(common.LogText("failed to update tenant user used quota: %s", err.Error()))
	}
}

// UpdateTenantUserUsedQuota adjusts accumulated usage inside tenantID without
// incrementing request_count (used by async task settlement and refunds).
func UpdateTenantUserUsedQuota(tenantID, userID int, quota int) {
	if tenantID <= 0 {
		UpdateUserUsedQuota(userID, quota)
		return
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		common.SysLog(common.LogText("failed to resolve tenant %d for usage update: %s", tenantID, err.Error()))
		return
	}
	if tenant.Slug == "default" {
		UpdateUserUsedQuota(userID, quota)
		return
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if _, err := EnsureTenantUserAccountWithTx(tx, tenantID, userID); err != nil {
			return err
		}
		return tx.Model(&TenantUserAccount{}).
			Where("tenant_id = ? AND user_id = ?", tenantID, userID).
			Update("used_quota", gorm.Expr("used_quota + ?", quota)).Error
	}); err != nil {
		common.SysLog(common.LogText("failed to update tenant user used quota: %s", err.Error()))
	}
}

// GetTenantUserGroup returns the user's effective group inside tenantID,
// falling back to the legacy user group when unset or in the default tenant.
func GetTenantUserGroup(tenantID, userID int) string {
	effectiveID := resolveEffectiveTenantID(DB, tenantID)
	if effectiveID > 0 {
		var membership TenantMembership
		if err := DB.Select(commonGroupCol).
			Where("tenant_id = ? AND user_id = ?", effectiveID, userID).
			First(&membership).Error; err == nil && membership.Group != "" {
			return membership.Group
		}
	}
	user, err := GetUserById(userID, false)
	if err == nil && user != nil {
		return user.Group
	}
	return ""
}

// IsTenantMemberAccessible reports whether the user and target tenant are both
// enabled and the user retains active membership in that tenant.
func IsTenantMemberAccessible(tenantID, userID int) bool {
	owner, err := GetUserCache(userID)
	if err != nil || owner == nil || owner.Status != common.UserStatusEnabled {
		return false
	}
	effectiveID := resolveEffectiveTenantID(DB, tenantID)
	if effectiveID <= 0 {
		return true
	}
	var tenant Tenant
	if err := DB.Select("id", "status").First(&tenant, effectiveID).Error; err != nil {
		return false
	}
	if tenant.Status != common.UserStatusEnabled {
		return false
	}
	if owner.Role == common.RoleRootUser {
		return true
	}
	var membership TenantMembership
	err = DB.Select("status").
		Where("tenant_id = ? AND user_id = ?", effectiveID, userID).
		First(&membership).Error
	if err != nil {
		return false
	}
	return membership.Status == common.UserStatusEnabled
}

// ResolveEffectiveTenantID exposes resolveEffectiveTenantID for cross-package
// task and artifact attribution.
func ResolveEffectiveTenantID(tenantID int) int {
	return resolveEffectiveTenantID(DB, tenantID)
}
