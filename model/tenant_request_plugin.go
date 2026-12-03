package model

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"gorm.io/gorm"
)

// GetTenantRequestPluginInstances resolves only the selected tenant's instances.
// Legacy requests and the default tenant retain the existing runtime settings.
func GetTenantRequestPluginInstances(tenantID int) ([]request_plugin_setting.Instance, error) {
	if tenantID <= 0 {
		return request_plugin_setting.GetInstances(), nil
	}
	var tenant Tenant
	if err := DB.Select("id", "slug").First(&tenant, tenantID).Error; err != nil {
		return nil, err
	}
	if tenant.Slug == "default" {
		return request_plugin_setting.GetInstances(), nil
	}
	var option TenantOption
	err := DB.Where("tenant_id = ? AND "+commonKeyCol+" = ?", tenantID, request_plugin_setting.InstancesOption).First(&option).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return []request_plugin_setting.Instance{}, nil
	}
	if err != nil {
		return nil, err
	}
	var instances []request_plugin_setting.Instance
	if err := common.UnmarshalJsonStr(option.Value, &instances); err != nil {
		return nil, err
	}
	return instances, nil
}
