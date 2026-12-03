package model

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

var (
	ErrInvalidUserQuotaAdjustment = errors.New("invalid user quota adjustment")
	ErrUserQuotaPermission        = errors.New("cannot adjust quota for this user role")
	ErrTargetNotInTenant          = errors.New("target user is not a member of this tenant")
)

// UserQuotaAdjustment is the immutable database snapshot of a committed manual
// adjustment. Pending relay deductions in the quota cache are not part of it.
type UserQuotaAdjustment struct {
	UserID   int
	Username string
	Before   int
	After    int
}

func validateUserQuotaAdjustment(mode string, value int) error {
	if mode != "add" && mode != "subtract" && mode != "override" {
		return ErrInvalidUserQuotaAdjustment
	}
	if mode != "override" && value <= 0 {
		return ErrInvalidUserQuotaAdjustment
	}
	if value > common.MaxWalletQuota || value < -common.MaxWalletQuota {
		return ErrWalletQuotaLimitExceeded
	}
	return nil
}

// AdjustUserQuota adjusts the global wallet of any user. The target's global
// role gates the change; only the unscoped platform path may use it.
func AdjustUserQuota(userID, operatorRole int, mode string, value int) (*UserQuotaAdjustment, error) {
	if userID <= 0 {
		return nil, ErrInvalidUserQuotaAdjustment
	}
	if err := validateUserQuotaAdjustment(mode, value); err != nil {
		return nil, err
	}

	var adjustment UserQuotaAdjustment
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).First(&user, userID).Error; err != nil {
			return err
		}
		return applyUserQuotaAdjustment(tx, &user, user.Role, operatorRole, mode, value, &adjustment)
	})
	if err != nil {
		return nil, err
	}
	syncCommittedUserQuota(&adjustment)
	return &adjustment, nil
}

// AdjustTenantUserQuota adjusts the legacy wallet of a user who belongs to the
// tenant. Membership and the target's in-tenant role are locked and re-checked
// inside the transaction, so a target from another tenant or a role the
// operator may not manage is always rejected.
func AdjustTenantUserQuota(tenantID, userID, operatorRole int, mode string, value int) (*UserQuotaAdjustment, error) {
	if tenantID <= 0 || userID <= 0 {
		return nil, ErrInvalidUserQuotaAdjustment
	}
	if err := validateUserQuotaAdjustment(mode, value); err != nil {
		return nil, err
	}

	var adjustment UserQuotaAdjustment
	err := DB.Transaction(func(tx *gorm.DB) error {
		membershipQuery := tx.Where("tenant_id = ? AND user_id = ? AND status <> ?", tenantID, userID, TenantMembershipRemoved)
		var membership TenantMembership
		if err := lockForUpdate(membershipQuery).First(&membership).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrTargetNotInTenant
			}
			return err
		}
		var user User
		if err := lockForUpdate(tx).First(&user, userID).Error; err != nil {
			return err
		}
		return applyUserQuotaAdjustment(tx, &user, membership.Role, operatorRole, mode, value, &adjustment)
	})
	if err != nil {
		return nil, err
	}
	syncCommittedUserQuota(&adjustment)
	return &adjustment, nil
}

// applyUserQuotaAdjustment commits one adjustment for the locked user row,
// gating the change on the resolved target role against operatorRole.
func applyUserQuotaAdjustment(tx *gorm.DB, user *User, targetRole, operatorRole int, mode string, value int, adjustment *UserQuotaAdjustment) error {
	if operatorRole != common.RoleRootUser && operatorRole <= targetRole {
		return ErrUserQuotaPermission
	}
	if user.Quota > common.MaxWalletQuota || user.Quota < -common.MaxWalletQuota {
		return ErrWalletQuotaLimitExceeded
	}
	quota := decimal.NewFromInt(int64(value))
	switch mode {
	case "add":
		quota = decimal.NewFromInt(int64(user.Quota)).Add(quota)
	case "subtract":
		quota = decimal.NewFromInt(int64(user.Quota)).Sub(quota)
	}
	after, err := common.WalletQuotaFromDecimalStrict(quota)
	if err != nil {
		return ErrWalletQuotaLimitExceeded
	}
	// An unchanged override is a successful operation, including on MySQL
	// configurations that count only changed rows in RowsAffected.
	if after != user.Quota {
		result := tx.Model(&User{}).Where("id = ?", user.Id).Update("quota", after)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
	}
	*adjustment = UserQuotaAdjustment{UserID: user.Id, Username: user.Username, Before: user.Quota, After: after}
	return nil
}

// syncCommittedUserQuota applies only the committed difference, preserving
// outstanding reservations. Both balances are bounded above, so their
// difference fits in int64.
func syncCommittedUserQuota(adjustment *UserQuotaAdjustment) {
	delta := int64(adjustment.After) - int64(adjustment.Before)
	if delta == 0 {
		return
	}
	if err := cacheIncrUserQuota(adjustment.UserID, delta); err != nil {
		common.SysError(common.LogText("failed to sync manual quota adjustment for user %d: %s", adjustment.UserID, err))
	}
}
