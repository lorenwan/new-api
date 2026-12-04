package model

import (
	"math/rand"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"gorm.io/gorm"
)

// Checkin 签到记录
type Checkin struct {
	Id           int    `json:"id" gorm:"primaryKey;autoIncrement"`
	TenantID     int    `json:"-" gorm:"not null;default:0;uniqueIndex:idx_tenant_user_checkin_date,priority:1"`
	UserId       int    `json:"user_id" gorm:"not null;uniqueIndex:idx_tenant_user_checkin_date,priority:2"`
	CheckinDate  string `json:"checkin_date" gorm:"type:varchar(10);not null;uniqueIndex:idx_tenant_user_checkin_date,priority:3"` // 格式: YYYY-MM-DD
	QuotaAwarded int    `json:"quota_awarded" gorm:"not null"`
	CreatedAt    int64  `json:"created_at" gorm:"bigint"`
}

// CheckinRecord 用于API返回的签到记录（不包含敏感字段）
type CheckinRecord struct {
	CheckinDate  string `json:"checkin_date"`
	QuotaAwarded int    `json:"quota_awarded"`
}

func (Checkin) TableName() string {
	return "checkins"
}

// TenantCheckinSetting reads check-in settings from the effective tenant options.
func TenantCheckinSetting(values map[string]string) operation_setting.CheckinSetting {
	setting := operation_setting.CheckinSetting{MinQuota: 1000, MaxQuota: 10000}
	setting.Enabled, _ = strconv.ParseBool(values["checkin_setting.enabled"])
	if minQuota, err := strconv.Atoi(values["checkin_setting.min_quota"]); err == nil {
		setting.MinQuota = minQuota
	}
	if maxQuota, err := strconv.Atoi(values["checkin_setting.max_quota"]); err == nil {
		setting.MaxQuota = maxQuota
	}
	return setting
}

func GetTenantCheckinSetting(tenantID int, isDefault bool) (operation_setting.CheckinSetting, error) {
	if isDefault {
		return *operation_setting.GetCheckinSetting(), nil
	}
	values, err := TenantOptions(tenantID)
	if err != nil {
		return operation_setting.CheckinSetting{}, err
	}
	return TenantCheckinSetting(values), nil
}

func UserCheckin(tenantID int, isDefault bool, userID int, setting operation_setting.CheckinSetting) (*Checkin, error) {
	if !setting.Enabled {
		return nil, common.NewMessage("Check-in feature is not enabled")
	}
	if err := common.ValidateWalletQuota(setting.MinQuota); err != nil {
		return nil, err
	}
	if err := common.ValidateWalletQuota(setting.MaxQuota); err != nil {
		return nil, err
	}
	quotaAwarded := setting.MinQuota
	if setting.MaxQuota > setting.MinQuota {
		quotaAwarded += rand.Intn(setting.MaxQuota - setting.MinQuota + 1)
	}

	now := time.Now()
	checkin := &Checkin{
		TenantID:     tenantID,
		UserId:       userID,
		CheckinDate:  now.Format("2006-01-02"),
		QuotaAwarded: quotaAwarded,
		CreatedAt:    now.Unix(),
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		var count int64
		if err := applyTenantFilter(tx.Model(&Checkin{}), "", tenantID, isDefault).
			Where("user_id = ? AND checkin_date = ?", userID, checkin.CheckinDate).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return common.NewMessage("Already checked in today")
		}
		if err := tx.Create(checkin).Error; err != nil {
			return common.NewMessage("Check-in failed, please try again later")
		}
		if quotaAwarded != 0 {
			if err := creditTenantWallet(tx, tenantID, userID, quotaAwarded, isDefault); err != nil {
				return common.NewMessage("Check-in failed: quota update error")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if isDefault && quotaAwarded != 0 {
		syncCreditUserQuotaCache(userID, quotaAwarded, "check-in")
	}
	return checkin, nil
}

func GetUserCheckinStats(tenantID int, isDefault bool, userID int, month string) (map[string]any, error) {
	query := applyTenantFilter(DB.Model(&Checkin{}), "", tenantID, isDefault).Where("user_id = ?", userID)
	var records []CheckinRecord
	if err := query.Session(&gorm.Session{}).
		Where("checkin_date >= ? AND checkin_date <= ?", month+"-01", month+"-31").
		Select("checkin_date", "quota_awarded").Order("checkin_date DESC").Find(&records).Error; err != nil {
		return nil, err
	}
	var todayCount int64
	if err := query.Session(&gorm.Session{}).
		Where("checkin_date = ?", time.Now().Format("2006-01-02")).Count(&todayCount).Error; err != nil {
		return nil, err
	}
	var totals struct {
		Count int64
		Quota int64
	}
	if err := query.Select("COUNT(*) AS count, COALESCE(SUM(quota_awarded), 0) AS quota").Scan(&totals).Error; err != nil {
		return nil, err
	}
	return map[string]any{
		"total_quota":      totals.Quota,
		"total_checkins":   totals.Count,
		"checkin_count":    len(records),
		"checked_in_today": todayCount != 0,
		"records":          records,
	}, nil
}
