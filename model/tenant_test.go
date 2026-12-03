package model

import (
	"errors"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTenantMemberRemovalRevokesOnlyOwnedKeysAndRetainsAccount(t *testing.T) {
	truncateTables(t)
	useUserCacheMiniRedis(t)
	var defaultTenant Tenant
	require.NoError(t, DB.Where("slug = ?", "default").First(&defaultTenant).Error)
	second := Tenant{Slug: "tenant-removal-test", Name: "Tenant removal test", Status: common.UserStatusEnabled}
	require.NoError(t, DB.Create(&second).Error)
	t.Cleanup(func() { require.NoError(t, DB.Delete(&second).Error) })

	user := User{Username: "tenant-removal-user", AffCode: "rm-tu", Status: common.UserStatusEnabled}
	require.NoError(t, DB.Create(&user).Error)
	for _, tenantID := range []int{defaultTenant.ID, second.ID} {
		require.NoError(t, DB.Create(&TenantMembership{
			TenantID: tenantID, UserID: user.Id, Group: "default",
			Role: common.RoleCommonUser, Status: common.UserStatusEnabled,
		}).Error)
		require.NoError(t, DB.Create(&TenantUserAccount{TenantID: tenantID, UserID: user.Id, Quota: 125}).Error)
	}
	legacy := Token{UserId: user.Id, Name: "legacy", Key: "fixture-legacy-default-key"}
	require.NoError(t, legacy.Insert())
	current := Token{UserId: user.Id, Name: "current", Key: "fixture-explicit-tenant-key"}
	require.NoError(t, current.InsertForTenant(second.ID))
	for _, token := range []Token{legacy, current} {
		_, err := GetTokenByKey(token.Key, true)
		require.NoError(t, err)
		_, err = cacheGetTokenByKey(token.Key)
		require.NoError(t, err)
	}

	rollback := errors.New("rollback removal")
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := RemoveTenantMemberWithTx(tx, second.ID, user.Id); err != nil {
			return err
		}
		return rollback
	})
	require.ErrorIs(t, err, rollback)
	_, err = GetTokenByKey(current.Key, false)
	require.NoError(t, err, "a rolled-back removal preserves the key")

	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		return RemoveTenantMemberWithTx(tx, second.ID, user.Id)
	}))
	_, err = GetTokenByKey(current.Key, false)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = GetTokenByKey(legacy.Key, false)
	require.NoError(t, err)
	late := Token{UserId: user.Id, Name: "late", Key: "fixture-late-tenant-key"}
	require.Error(t, late.InsertForTenant(second.ID))

	var account TenantUserAccount
	require.NoError(t, DB.First(&account, "tenant_id = ? AND user_id = ?", second.ID, user.Id).Error)
	assert.Equal(t, 125, account.Quota)
	require.NoError(t, DB.Model(&TenantMembership{}).Where("tenant_id = ? AND user_id = ?", second.ID, user.Id).Update("status", common.UserStatusEnabled).Error)
	_, err = GetTokenByKey(current.Key, false)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound, "rejoining does not restore the key")
	require.NoError(t, late.InsertForTenant(second.ID))
	require.NoError(t, DB.Transaction(func(tx *gorm.DB) error {
		return RemoveTenantMemberWithTx(tx, defaultTenant.ID, user.Id)
	}))
	_, err = GetTokenByKey(legacy.Key, false)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = GetTokenByKey(late.Key, false)
	assert.NoError(t, err, "a default-tenant removal preserves the other tenant's key")
}
