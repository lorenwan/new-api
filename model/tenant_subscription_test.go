package model

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"testing"
	"time"
)

func TestTenantSubscriptionDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		for _, upgrade := range []bool{false, true} {
			name := dialect + "/fresh"
			if upgrade {
				name = dialect + "/upgrade_rc52"
			}
			t.Run(name, func(t *testing.T) {
				db := openIsolatedCatalogTestDB(t, dialect)
				oldDB, oldLog := DB, LOG_DB
				oldMain, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
				DB, LOG_DB = db, db
				mainType := common.DatabaseType(dialect)
				if dialect == "postgres" {
					mainType = common.DatabaseTypePostgreSQL
				}
				common.SetDatabaseTypes(mainType, mainType)
				initCol()
				t.Cleanup(func() {
					DB, LOG_DB = oldDB, oldLog
					common.SetDatabaseTypes(oldMain, oldLogType)
					initCol()
					_ = PurgeSubscriptionPlanCache()
				})
				require.NoError(t, PurgeSubscriptionPlanCache())
				require.NoError(t, db.AutoMigrate(&Tenant{}, &TenantMembership{}, &TenantUserAccount{}, &User{}, &Log{}, &TopUp{}))
				if upgrade {
					createLegacySubscriptionSchemas(t, db)
				}
				require.NoError(t, migrateTenantSubscriptionSchemas(db))
				recorder := &migrationSQLRecorder{}
				require.NoError(t, migrateTenantSubscriptionSchemas(db.Session(&gorm.Session{Logger: recorder})))
				assert.Empty(t, recorder.schemaMutations(), "second startup must preserve schema")
				assert.False(t, db.Migrator().HasIndex(&SubscriptionPreConsumeRecord{}, "idx_subscription_pre_consume_records_request_id"))
				assert.True(t, db.Migrator().HasIndex(&SubscriptionPreConsumeRecord{}, "idx_subscription_tenant_request"))
				if upgrade {
					var record SubscriptionPreConsumeRecord
					require.NoError(t, db.First(&record, 700).Error)
					assert.Equal(t, "legacy-request", record.RequestId)
					assert.Zero(t, record.TenantID)
				}
				require.NoError(t, db.Create(&[]Tenant{{ID: 1, Slug: "default", Name: "Default", Status: 1}, {ID: 2, Slug: "a", Name: "A", Status: 1}, {ID: 3, Slug: "b", Name: "B", Status: 1}}).Error)
				user := User{Id: 901, Username: "tenant-subscription", Password: "unused", Status: 1, Role: 1, Quota: 10000000, Group: "default"}
				require.NoError(t, db.Create(&user).Error)
				for _, tid := range []int{1, 2, 3} {
					require.NoError(t, db.Create(&TenantMembership{TenantID: tid, UserID: user.Id, Group: "default", Status: 1, Role: 1}).Error)
					require.NoError(t, db.Create(&TenantUserAccount{TenantID: tid, UserID: user.Id, Quota: 10000000}).Error)
				}
				plans := []SubscriptionPlan{{TenantID: 2, Title: "same", PriceAmount: 1, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 100, Enabled: true, UpgradeGroup: "a-pro", DowngradeGroup: "a-basic"}, {TenantID: 3, Title: "same", PriceAmount: 1, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 100, Enabled: true, UpgradeGroup: "b-pro"}}
				for i := range plans {
					require.NoError(t, db.Create(&plans[i]).Error)
				}
				_, err := GetSubscriptionPlanById(plans[1].Id, 2)
				require.Error(t, err)
				require.Error(t, PurchaseSubscriptionWithBalance(user.Id, plans[1].Id, 2))
				require.NoError(t, db.Model(&TenantUserAccount{}).Where("tenant_id = ? AND user_id = ?", 2, user.Id).Update("quota", 0).Error)
				require.Error(t, PurchaseSubscriptionWithBalance(user.Id, plans[0].Id, 2))
				require.NoError(t, db.Model(&TenantUserAccount{}).Where("tenant_id = ? AND user_id = ?", 2, user.Id).Update("quota", 10000000).Error)
				require.NoError(t, PurchaseSubscriptionWithBalance(user.Id, plans[0].Id, 2))
				require.NoError(t, PurchaseSubscriptionWithBalance(user.Id, plans[1].Id, 3))
				var account TenantUserAccount
				require.NoError(t, db.First(&account, "tenant_id = ? AND user_id = ?", 2, user.Id).Error)
				assert.Equal(t, 10000000-int(common.QuotaPerUnit), account.Quota)
				require.NoError(t, db.First(&user, user.Id).Error)
				assert.Equal(t, 10000000, user.Quota)
				assert.Equal(t, "default", user.Group)
				subsA, err := GetAllUserSubscriptions(user.Id, 2)
				require.NoError(t, err)
				require.Len(t, subsA, 1)
				subsB, err := GetAllUserSubscriptions(user.Id, 3)
				require.NoError(t, err)
				require.Len(t, subsB, 1)
				subA, subB := subsA[0].Subscription, subsB[0].Subscription
				_, err = AdminInvalidateUserSubscription(subB.Id, 2)
				require.Error(t, err)
				_, err = AdminDeleteUserSubscription(subB.Id, 2)
				require.Error(t, err)
				_, err = AdminResetUserSubscriptionsByPlan(user.Id, plans[1].Id, true, 2)
				require.Error(t, err)
				a, err := PreConsumeUserSubscription("same-request", user.Id, "m", 0, 10, 2)
				require.NoError(t, err)
				assert.Equal(t, subA.Id, a.UserSubscriptionId)
				b, err := PreConsumeUserSubscription("same-request", user.Id, "m", 0, 20, 3)
				require.NoError(t, err)
				assert.Equal(t, subB.Id, b.UserSubscriptionId)
				_, err = PreConsumeUserSubscription("same-request", user.Id, "m", 0, 99, 2)
				require.NoError(t, err)
				require.Error(t, PostConsumeUserSubscriptionDelta(subB.Id, 1, 2))
				applied, err := SettleUserSubscriptionDelta(subA.Id, 5, 2)
				require.NoError(t, err)
				assert.EqualValues(t, 5, applied)
				require.NoError(t, RefundSubscriptionPreConsume("same-request", 3))
				require.NoError(t, RefundSubscriptionPreConsume("same-request", 3))
				require.NoError(t, db.First(subA, subA.Id).Error)
				assert.EqualValues(t, 15, subA.AmountUsed)
				require.NoError(t, db.First(subB, subB.Id).Error)
				assert.Zero(t, subB.AmountUsed)
				reset, err := AdminResetPlanSubscriptions(plans[0].Id, false, 2)
				require.NoError(t, err)
				assert.Equal(t, 1, reset.ResetCount)
				require.NoError(t, db.Model(subA).Update("end_time", time.Now().Unix()-2).Error)
				_, err = ExpireDueSubscriptions(100)
				require.NoError(t, err)
				var member TenantMembership
				require.NoError(t, db.First(&member, "tenant_id = ? AND user_id = ?", 2, user.Id).Error)
				assert.Equal(t, "a-basic", member.Group)
				member = TenantMembership{}
				require.NoError(t, db.First(&member, "tenant_id = ? AND user_id = ?", 3, user.Id).Error)
				assert.Equal(t, "b-pro", member.Group)
				require.NoError(t, db.First(subB, subB.Id).Error)
				assert.Equal(t, "active", subB.Status)
			})
		}
	}
}

// These schemas are copied from v1.0.0-rc.52 for the upgrade contract.
type legacyTenantSubscriptionPlan struct {
	Id int `json:"id"`

	Title    string `json:"title" gorm:"type:varchar(128);not null"`
	Subtitle string `json:"subtitle" gorm:"type:varchar(255);default:''"`

	// Display money amount (follow existing code style: float64 for money)
	PriceAmount float64 `json:"price_amount" gorm:"type:decimal(10,6);not null;default:0"`
	Currency    string  `json:"currency" gorm:"type:varchar(8);not null;default:'USD'"`

	DurationUnit  string `json:"duration_unit" gorm:"type:varchar(16);not null;default:'month'"`
	DurationValue int    `json:"duration_value" gorm:"type:int;not null;default:1"`
	CustomSeconds int64  `json:"custom_seconds" gorm:"type:bigint;not null;default:0"`

	Enabled   bool `json:"enabled" gorm:"default:true"`
	SortOrder int  `json:"sort_order" gorm:"type:int;default:0"`

	AllowBalancePay *bool `json:"allow_balance_pay"`

	// Allow falling back to wallet balance after subscription quota is exhausted (empty = true)
	AllowWalletOverflow *bool `json:"allow_wallet_overflow"`

	StripePriceId         string `json:"stripe_price_id" gorm:"type:varchar(128);default:''"`
	CreemProductId        string `json:"creem_product_id" gorm:"type:varchar(128);default:''"`
	WaffoPancakeProductId string `json:"waffo_pancake_product_id" gorm:"type:varchar(128);default:''"`

	// Max purchases per user (0 = unlimited)
	MaxPurchasePerUser int `json:"max_purchase_per_user" gorm:"type:int;default:0"`

	// Upgrade user group after purchase (empty = no change)
	UpgradeGroup string `json:"upgrade_group" gorm:"type:varchar(64);default:''"`

	// Downgrade user group on expiry (empty = revert to the group held before purchase)
	DowngradeGroup string `json:"downgrade_group" gorm:"type:varchar(64);default:''"`

	// Total quota (amount in quota units, 0 = unlimited)
	TotalAmount int64 `json:"total_amount" gorm:"type:bigint;not null;default:0"`

	// Quota reset period for plan
	QuotaResetPeriod        string `json:"quota_reset_period" gorm:"type:varchar(16);default:'never'"`
	QuotaResetCustomSeconds int64  `json:"quota_reset_custom_seconds" gorm:"type:bigint;default:0"`

	CreatedAt int64 `json:"created_at" gorm:"bigint"`
	UpdatedAt int64 `json:"updated_at" gorm:"bigint"`
}
type legacyTenantSubscriptionOrder struct {
	Id     int     `json:"id"`
	UserId int     `json:"user_id" gorm:"index"`
	PlanId int     `json:"plan_id" gorm:"index"`
	Money  float64 `json:"money"`

	TradeNo         string `json:"trade_no" gorm:"unique;type:varchar(255);index"`
	PaymentMethod   string `json:"payment_method" gorm:"type:varchar(50)"`
	PaymentProvider string `json:"payment_provider" gorm:"type:varchar(50);default:''"`
	Status          string `json:"status"`
	CreateTime      int64  `json:"create_time"`
	CompleteTime    int64  `json:"complete_time"`

	ProviderPayload string `json:"provider_payload" gorm:"type:text"`
}
type legacyTenantUserSubscription struct {
	Id     int `json:"id"`
	UserId int `json:"user_id" gorm:"index;index:idx_user_sub_active,priority:1"`
	PlanId int `json:"plan_id" gorm:"index"`

	AmountTotal int64 `json:"amount_total" gorm:"type:bigint;not null;default:0"`
	AmountUsed  int64 `json:"amount_used" gorm:"type:bigint;not null;default:0"`

	StartTime int64  `json:"start_time" gorm:"bigint"`
	EndTime   int64  `json:"end_time" gorm:"bigint;index;index:idx_user_sub_active,priority:3"`
	Status    string `json:"status" gorm:"type:varchar(32);index;index:idx_user_sub_active,priority:2"` // active/expired/cancelled

	Source string `json:"source" gorm:"type:varchar(32);default:'order'"` // order/admin

	LastResetTime int64 `json:"last_reset_time" gorm:"type:bigint;default:0"`
	NextResetTime int64 `json:"next_reset_time" gorm:"type:bigint;default:0;index"`

	UpgradeGroup  string `json:"upgrade_group" gorm:"type:varchar(64);default:''"`
	PrevUserGroup string `json:"prev_user_group" gorm:"type:varchar(64);default:''"`

	// Downgrade target group on expiry (snapshot from plan; empty = revert to PrevUserGroup)
	DowngradeGroup string `json:"downgrade_group" gorm:"type:varchar(64);default:''"`

	// Whether wallet fallback is allowed after this subscription's quota is exhausted (snapshot from plan)
	AllowWalletOverflow bool `json:"allow_wallet_overflow"`

	CreatedAt int64 `json:"created_at" gorm:"bigint"`
	UpdatedAt int64 `json:"updated_at" gorm:"bigint"`
}
type legacyTenantSubscriptionPreConsumeRecord struct {
	Id                 int    `json:"id"`
	RequestId          string `json:"request_id" gorm:"type:varchar(64);uniqueIndex"`
	UserId             int    `json:"user_id" gorm:"index"`
	UserSubscriptionId int    `json:"user_subscription_id" gorm:"index"`
	PreConsumed        int64  `json:"pre_consumed" gorm:"type:bigint;not null;default:0"`
	Status             string `json:"status" gorm:"type:varchar(32);index"` // consumed/refunded
	CreatedAt          int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt          int64  `json:"updated_at" gorm:"bigint;index"`
}

func createLegacySubscriptionSchemas(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Table("subscription_plans").AutoMigrate(&legacyTenantSubscriptionPlan{}))
	require.NoError(t, db.Table("subscription_orders").AutoMigrate(&legacyTenantSubscriptionOrder{}))
	require.NoError(t, db.Table("user_subscriptions").AutoMigrate(&legacyTenantUserSubscription{}))
	require.NoError(t, db.Table("subscription_pre_consume_records").AutoMigrate(&legacyTenantSubscriptionPreConsumeRecord{}))
	require.NoError(t, db.Table("subscription_pre_consume_records").Create(&legacyTenantSubscriptionPreConsumeRecord{Id: 700, RequestId: "legacy-request", UserId: 1, UserSubscriptionId: 1, PreConsumed: 10, Status: "consumed"}).Error)
}
