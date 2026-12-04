package model

import (
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestSearchRedemptionsFiltersAndPaginates(t *testing.T) {
	require.NoError(t, DB.AutoMigrate(&Redemption{}))
	require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(&Redemption{}).Error)
	t.Cleanup(func() {
		require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(&Redemption{}).Error)
	})

	now := common.GetTimestamp()
	redemptions := []Redemption{
		{Id: 1, Name: "alpha-active", Key: "00000000000000000000000000000001", Status: common.RedemptionCodeStatusEnabled, ExpiredTime: 0},
		{Id: 2, Name: "alpha-future", Key: "00000000000000000000000000000002", Status: common.RedemptionCodeStatusEnabled, ExpiredTime: now + 3600},
		{Id: 3, Name: "alpha-expired", Key: "00000000000000000000000000000003", Status: common.RedemptionCodeStatusEnabled, ExpiredTime: now - 10},
		{Id: 4, Name: "beta-disabled", Key: "00000000000000000000000000000004", Status: common.RedemptionCodeStatusDisabled, ExpiredTime: 0},
		{Id: 5, Name: "beta-used", Key: "00000000000000000000000000000005", Status: common.RedemptionCodeStatusUsed, ExpiredTime: 0},
	}
	require.NoError(t, DB.Create(&redemptions).Error)

	tests := []struct {
		name      string
		keyword   string
		status    string
		startIdx  int
		num       int
		wantTotal int64
		wantIds   []int
	}{
		{
			name:      "no filters returns all rows",
			num:       10,
			wantTotal: 5,
			wantIds:   []int{5, 4, 3, 2, 1},
		},
		{
			name:      "keyword filters by name prefix",
			keyword:   "alpha",
			num:       10,
			wantTotal: 3,
			wantIds:   []int{3, 2, 1},
		},
		{
			name:      "enabled status excludes expired rows",
			status:    "1",
			num:       10,
			wantTotal: 2,
			wantIds:   []int{2, 1},
		},
		{
			name:      "expired status returns enabled expired rows",
			status:    "expired",
			num:       10,
			wantTotal: 1,
			wantIds:   []int{3},
		},
		{
			name:      "disabled status",
			status:    "2",
			num:       10,
			wantTotal: 1,
			wantIds:   []int{4},
		},
		{
			name:      "used status",
			status:    "3",
			num:       10,
			wantTotal: 1,
			wantIds:   []int{5},
		},
		{
			name:      "pagination keeps unpaged total",
			startIdx:  1,
			num:       2,
			wantTotal: 5,
			wantIds:   []int{4, 3},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows, total, err := SearchRedemptions(0, true, tt.keyword, tt.status, tt.startIdx, tt.num)
			require.NoError(t, err)
			assert.Equal(t, tt.wantTotal, total)
			gotIds := make([]int, 0, len(rows))
			for _, row := range rows {
				gotIds = append(gotIds, row.Id)
			}
			assert.Equal(t, tt.wantIds, gotIds)
		})
	}
}

func setupRedeemFixture(t *testing.T, quota int) (userId int, key string) {
	t.Helper()
	require.NoError(t, DB.AutoMigrate(&Redemption{}))
	require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(&Redemption{}).Error)
	t.Cleanup(func() {
		require.NoError(t, DB.Session(&gorm.Session{AllowGlobalUpdate: true}).Unscoped().Delete(&Redemption{}).Error)
		DB.Exec("DELETE FROM users")
		DB.Exec("DELETE FROM logs")
	})

	user := &User{Username: "redeem-user", Password: "password", Status: common.UserStatusEnabled, Quota: 0}
	require.NoError(t, DB.Create(user).Error)

	key = "10000000000000000000000000000001"
	redemption := &Redemption{
		Name:        "redeem-test",
		Key:         key,
		Status:      common.RedemptionCodeStatusEnabled,
		Quota:       quota,
		CreatedTime: common.GetTimestamp(),
	}
	require.NoError(t, DB.Create(redemption).Error)
	return user.Id, key
}

func TestRedeemCreditsQuotaExactlyOnce(t *testing.T) {
	userId, key := setupRedeemFixture(t, 500)

	quota, err := Redeem(0, true, key, userId)
	require.NoError(t, err)
	assert.Equal(t, 500, quota)

	var user User
	require.NoError(t, DB.First(&user, "id = ?", userId).Error)
	assert.Equal(t, 500, user.Quota)

	var redemption Redemption
	require.NoError(t, DB.First(&redemption, "name = ?", "redeem-test").Error)
	assert.Equal(t, common.RedemptionCodeStatusUsed, redemption.Status)
	assert.Equal(t, userId, redemption.UsedUserId)

	// Redeeming the same code again must fail and must not credit quota.
	_, err = Redeem(0, true, key, userId)
	require.Error(t, err)
	require.NoError(t, DB.First(&user, "id = ?", userId).Error)
	assert.Equal(t, 500, user.Quota)
}

func TestRedeemRejectsWalletOverflow(t *testing.T) {
	userId, key := setupRedeemFixture(t, 11)
	require.NoError(t, DB.Model(&User{}).Where("id = ?", userId).Update("quota", common.MaxWalletQuota-10).Error)

	_, err := Redeem(0, true, key, userId)
	require.ErrorIs(t, err, ErrRedeemFailed)

	var user User
	require.NoError(t, DB.First(&user, "id = ?", userId).Error)
	assert.Equal(t, common.MaxWalletQuota-10, user.Quota)

	var redemption Redemption
	require.NoError(t, DB.First(&redemption, "key = ?", key).Error)
	assert.Equal(t, common.RedemptionCodeStatusEnabled, redemption.Status)
}

func TestRedemptionQuotaRejectsWalletOverflow(t *testing.T) {
	setupRedeemFixture(t, 500)

	redemption := &Redemption{
		Name:        "overflow-redemption",
		Key:         "10000000000000000000000000000002",
		Status:      common.RedemptionCodeStatusEnabled,
		Quota:       common.MaxWalletQuota + 1,
		CreatedTime: common.GetTimestamp(),
	}
	require.Error(t, redemption.Insert())
}

// Exactly one of several concurrent redeems of the same code may win, and
// quota must be credited exactly once.
func TestRedeemConcurrentSingleSuccess(t *testing.T) {
	userId, key := setupRedeemFixture(t, 300)

	const goroutines = 5
	successes := make([]bool, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			if _, err := Redeem(0, true, key, userId); err == nil {
				successes[idx] = true
			}
		}(i)
	}
	wg.Wait()

	successCount := 0
	for _, ok := range successes {
		if ok {
			successCount++
		}
	}
	assert.Equal(t, 1, successCount, "exactly one concurrent redeem should succeed")

	var user User
	require.NoError(t, DB.First(&user, "id = ?", userId).Error)
	assert.Equal(t, 300, user.Quota, "quota must be credited exactly once")
}

type releasedCheckin struct {
	Id           int    `json:"id" gorm:"primaryKey;autoIncrement"`
	UserId       int    `json:"user_id" gorm:"not null;uniqueIndex:idx_user_checkin_date"`
	CheckinDate  string `json:"checkin_date" gorm:"type:varchar(10);not null;uniqueIndex:idx_user_checkin_date"` // 格式: YYYY-MM-DD
	QuotaAwarded int    `json:"quota_awarded" gorm:"not null"`
	CreatedAt    int64  `json:"created_at" gorm:"bigint"`
}

type releasedRedemption struct {
	Id           int            `json:"id"`
	UserId       int            `json:"user_id"`
	Key          string         `json:"key" gorm:"type:char(32);uniqueIndex"`
	Status       int            `json:"status" gorm:"default:1"`
	Name         string         `json:"name" gorm:"index"`
	Quota        int            `json:"quota" gorm:"default:100"`
	CreatedTime  int64          `json:"created_time" gorm:"bigint"`
	RedeemedTime int64          `json:"redeemed_time" gorm:"bigint"`
	Count        int            `json:"count" gorm:"-:all"` // only for api request
	UsedUserId   int            `json:"used_user_id"`
	DeletedAt    gorm.DeletedAt `gorm:"index"`
	ExpiredTime  int64          `json:"expired_time" gorm:"bigint"` // 过期时间，0 表示不过期
}

func TestTenantRewardsDatabaseMatrix(t *testing.T) {
	for _, dialect := range []struct {
		name string
		kind common.DatabaseType
	}{
		{"sqlite", common.DatabaseTypeSQLite},
		{"mysql", common.DatabaseTypeMySQL},
		{"postgres", common.DatabaseTypePostgreSQL},
	} {
		for _, upgrade := range []bool{false, true} {
			name := dialect.name + "/fresh"
			if upgrade {
				name = dialect.name + "/upgrade"
			}
			t.Run(name, func(t *testing.T) {
				db := openIsolatedCatalogTestDB(t, dialect.name)
				previousDB, previousLogDB := DB, LOG_DB
				previousMain, previousLog := common.MainDatabaseType(), common.LogDatabaseType()
				previousRedis := common.RedisEnabled
				DB, LOG_DB = db, db
				common.SetDatabaseTypes(dialect.kind, dialect.kind)
				common.RedisEnabled = false
				t.Cleanup(func() {
					DB, LOG_DB = previousDB, previousLogDB
					common.SetDatabaseTypes(previousMain, previousLog)
					common.RedisEnabled = previousRedis
				})
				today := time.Now().Format("2006-01-02")
				if upgrade {
					require.NoError(t, db.Table("checkins").AutoMigrate(&releasedCheckin{}))
					require.NoError(t, db.Table("redemptions").AutoMigrate(&releasedRedemption{}))
					require.NoError(t, db.Table("checkins").Create(&releasedCheckin{Id: 51, UserId: 100, CheckinDate: today, QuotaAwarded: 10}).Error)
					require.NoError(t, db.Table("redemptions").Create(&releasedRedemption{Id: 51, Key: "legacy01234567890123456789012345", Name: "legacy01234567890123456789012345", Quota: 10}).Error)
				}
				for range 2 {
					require.NoError(t, migrateDB())
				}
				require.False(t, db.Migrator().HasIndex(&Checkin{}, "idx_user_checkin_date"))
				require.True(t, db.Migrator().HasIndex(&Checkin{}, "idx_tenant_user_checkin_date"))
				var def Tenant
				require.NoError(t, db.Where("slug = ?", "default").First(&def).Error)
				a := Tenant{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled}
				b := Tenant{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled}
				require.NoError(t, db.Create(&a).Error)
				require.NoError(t, db.Create(&b).Error)
				user := User{Id: 100, Username: "wallet-owner", AffCode: "reward257", Quota: 100}
				require.NoError(t, CreateUserInDefaultTenant(&user))
				for _, tenant := range []Tenant{a, b} {
					require.NoError(t, db.Create(&TenantMembership{TenantID: tenant.ID, UserID: user.Id, Role: common.RoleCommonUser, Status: common.UserStatusEnabled}).Error)
				}

				award := operation_setting.CheckinSetting{Enabled: true, MinQuota: 30, MaxQuota: 30}
				for _, tenant := range []Tenant{a, b} {
					_, err := UserCheckin(tenant.ID, false, user.Id, award)
					require.NoError(t, err)
					_, err = UserCheckin(tenant.ID, false, user.Id, award)
					require.ErrorContains(t, err, "Already checked in today")
					stats, err := GetUserCheckinStats(tenant.ID, false, user.Id, today[:7])
					require.NoError(t, err)
					assert.EqualValues(t, 30, stats["total_quota"])
					assert.EqualValues(t, 1, stats["total_checkins"])
				}

				code := Redemption{TenantID: b.ID, Key: "beta-reward", Name: "reward", Quota: 25}
				require.NoError(t, code.Insert())
				_, err := Redeem(a.ID, false, code.Key, user.Id)
				require.ErrorIs(t, err, ErrRedeemFailed)
				deleted, err := BatchDeleteRedemptions(a.ID, false, []int{code.Id})
				require.NoError(t, err)
				assert.Zero(t, deleted)
				_, total, err := SearchRedemptions(a.ID, false, "reward", "", 0, 10)
				require.NoError(t, err)
				assert.Zero(t, total)

				quota, err := Redeem(b.ID, false, code.Key, user.Id)
				require.NoError(t, err)
				assert.Equal(t, 25, quota)
				_, err = Redeem(b.ID, false, code.Key, user.Id)
				require.ErrorIs(t, err, ErrRedeemFailed)
				walletA, err := GetTenantUserAccount(a.ID, user.Id)
				require.NoError(t, err)
				walletB, err := GetTenantUserAccount(b.ID, user.Id)
				require.NoError(t, err)
				assert.Equal(t, 30, walletA.Quota)
				assert.Equal(t, 55, walletB.Quota)

				if upgrade {
					_, err := UserCheckin(def.ID, true, user.Id, award)
					require.ErrorContains(t, err, "Already checked in today")
					old, err := GetRedemptionById(def.ID, true, 51)
					require.NoError(t, err)
					assert.Equal(t, "legacy01234567890123456789012345", old.Key)
					quota, err := Redeem(def.ID, true, old.Key, user.Id)
					require.NoError(t, err)
					assert.Equal(t, 10, quota)
					legacyWallet, err := GetTenantUserAccount(def.ID, user.Id)
					require.NoError(t, err)
					assert.Equal(t, 110, legacyWallet.Quota)
				}
			})
		}
	}
}

func TestTransferAffQuotaToQuotaSyncsDefaultTenantAccount(t *testing.T) {
	previousDB, previousLogDB := DB, LOG_DB
	db := openIsolatedCatalogTestDB(t, "sqlite")
	DB, LOG_DB = db, db
	t.Cleanup(func() {
		DB, LOG_DB = previousDB, previousLogDB
	})
	require.NoError(t, db.AutoMigrate(&Tenant{}, &TenantMembership{}, &TenantUserAccount{}, &User{}))
	def := Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&def).Error)

	transferAmount := int(common.QuotaPerUnit) * 2
	user := User{Id: 201, Username: "aff-owner", AffCode: "aff201", Quota: 100, AffQuota: transferAmount + 50}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, db.Create(&TenantUserAccount{TenantID: def.ID, UserID: user.Id, Quota: 100, AffQuota: transferAmount + 50}).Error)

	require.NoError(t, user.TransferAffQuotaToQuota(transferAmount))

	var refreshedUser User
	require.NoError(t, db.First(&refreshedUser, user.Id).Error)
	assert.Equal(t, 100+transferAmount, refreshedUser.Quota)
	assert.Equal(t, 50, refreshedUser.AffQuota)

	account, err := GetTenantUserAccount(def.ID, user.Id)
	require.NoError(t, err)
	assert.Equal(t, 100+transferAmount, account.Quota)
	assert.Equal(t, 50, account.AffQuota)
}
