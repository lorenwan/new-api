package model

import (
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const (
	DeploymentProviderIoNet = "io.net"

	DeploymentReconcileStatusPending        = "pending"
	DeploymentReconcileStatusBound          = "bound"
	DeploymentReconcileStatusBindFailed     = "bind_failed"
	DeploymentReconcileStatusExternalFailed = "external_failed"
	DeploymentReconcileStatusReconciled     = "reconciled"
	DeploymentReconcileStatusDismissed      = "dismissed"
)

var (
	ErrDeploymentBoundToAnotherTenant = errors.New("external deployment is already bound to another tenant")
	ErrDeploymentNotOwned             = errors.New("deployment does not belong to current tenant")
)

// TenantDeployment records which tenant owns an external model deployment.
type TenantDeployment struct {
	Provider             string `json:"provider" gorm:"primaryKey;type:varchar(32);size:32;not null;index:idx_tenant_deployments_tenant_provider,priority:2"`
	ExternalDeploymentID string `json:"external_deployment_id" gorm:"primaryKey;type:varchar(128);size:128;not null"`
	TenantID             int    `json:"tenant_id" gorm:"not null;index:idx_tenant_deployments_tenant_provider,priority:1"`
	CreatedBy            int    `json:"created_by" gorm:"not null;default:0"`
	ResourceName         string `json:"resource_name" gorm:"type:varchar(255);default:''"`
	CreatedAt            int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt            int64  `json:"updated_at" gorm:"bigint"`
}

func (TenantDeployment) TableName() string {
	return "tenant_deployments"
}

// TenantDeploymentReconciliation tracks external deployment creation intents
// and local binding failures so orphaned external deployments can be matched to a tenant.
type TenantDeploymentReconciliation struct {
	ID                   int    `json:"id"`
	TenantID             int    `json:"tenant_id" gorm:"not null;index:idx_tenant_deploy_reconcile_lookup,priority:1"`
	UserID               int    `json:"user_id" gorm:"not null;default:0"`
	Provider             string `json:"provider" gorm:"type:varchar(32);size:32;not null;index:idx_tenant_deploy_reconcile_lookup,priority:2"`
	ResourceName         string `json:"resource_name" gorm:"type:varchar(255);not null;default:'';index:idx_tenant_deploy_reconcile_name"`
	ExternalDeploymentID string `json:"external_deployment_id" gorm:"type:varchar(128);default:'';index:idx_tenant_deploy_reconcile_ext"`
	Status               string `json:"status" gorm:"type:varchar(32);not null;index:idx_tenant_deploy_reconcile_lookup,priority:3"`
	ErrorMessage         string `json:"error_message" gorm:"type:text"`
	RequestSummary       string `json:"request_summary" gorm:"type:text"`
	ReconciledBy         int    `json:"reconciled_by" gorm:"not null;default:0"`
	ReconciledAt         int64  `json:"reconciled_at" gorm:"bigint;default:0"`
	CreatedAt            int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt            int64  `json:"updated_at" gorm:"bigint"`
}

func (TenantDeploymentReconciliation) TableName() string {
	return "tenant_deployment_reconciliations"
}

type ExternalDeploymentCandidate struct {
	ExternalDeploymentID string `json:"external_deployment_id"`
	ResourceName         string `json:"resource_name"`
}

type AutoReconcileSkippedItem struct {
	ReconcileID          int    `json:"reconcile_id"`
	TenantID             int    `json:"tenant_id"`
	ResourceName         string `json:"resource_name"`
	ExternalDeploymentID string `json:"external_deployment_id,omitempty"`
	Reason               string `json:"reason"`
}

type AutoReconcileResult struct {
	ReconciledCount int                        `json:"reconciled_count"`
	ReconciledIDs   []int                      `json:"reconciled_ids"`
	Bindings        []TenantDeployment         `json:"bindings"`
	Skipped         []AutoReconcileSkippedItem `json:"skipped"`
}

func normalizeDeploymentProvider(provider string) string {
	p := strings.TrimSpace(provider)
	if p == "" {
		return DeploymentProviderIoNet
	}
	return p
}

// ListTenantDeploymentIDs returns all external deployment IDs owned by the target tenant.
func ListTenantDeploymentIDs(provider string, tenantID int, isDefault bool) ([]string, error) {
	provider = normalizeDeploymentProvider(provider)
	tenantID, isDefault = resolveTenantFilterTarget(DB, tenantID)
	var ids []string
	query := applyTenantFilter(DB.Model(&TenantDeployment{}), "", tenantID, isDefault).
		Where("provider = ?", provider).
		Order("created_at desc")
	if err := query.Pluck("external_deployment_id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

// GetTenantDeploymentForTenant verifies ownership of an external deployment ID by the target tenant.
func GetTenantDeploymentForTenant(provider, externalID string, tenantID int, isDefault bool) (*TenantDeployment, error) {
	provider = normalizeDeploymentProvider(provider)
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		return nil, gorm.ErrRecordNotFound
	}
	tenantID, isDefault = resolveTenantFilterTarget(DB, tenantID)
	var rec TenantDeployment
	err := applyTenantFilter(DB, "", tenantID, isDefault).
		Where("provider = ? AND external_deployment_id = ?", provider, externalID).
		First(&rec).Error
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// UpdateTenantDeploymentResourceName updates the stored display name for a tenant-owned deployment.
func UpdateTenantDeploymentResourceName(provider, externalID string, tenantID int, isDefault bool, resourceName string) error {
	provider = normalizeDeploymentProvider(provider)
	externalID = strings.TrimSpace(externalID)
	resourceName = strings.TrimSpace(resourceName)
	if externalID == "" || resourceName == "" {
		return nil
	}
	tenantID, isDefault = resolveTenantFilterTarget(DB, tenantID)
	return applyTenantFilter(DB.Model(&TenantDeployment{}), "", tenantID, isDefault).
		Where("provider = ? AND external_deployment_id = ?", provider, externalID).
		Updates(map[string]any{
			"resource_name": resourceName,
			"updated_at":    common.GetTimestamp(),
		}).Error
}

// CreateDeploymentReconciliationIntent persists a pre-creation intent record before calling the external provider.
func CreateDeploymentReconciliationIntent(tenantID, userID int, provider, resourceName, requestSummary string) (*TenantDeploymentReconciliation, error) {
	effectiveTenantID := resolveEffectiveTenantID(DB, tenantID)
	if effectiveTenantID <= 0 {
		return nil, errors.New("tenant is required")
	}
	now := common.GetTimestamp()
	rec := &TenantDeploymentReconciliation{
		TenantID:       effectiveTenantID,
		UserID:         userID,
		Provider:       normalizeDeploymentProvider(provider),
		ResourceName:   strings.TrimSpace(resourceName),
		Status:         DeploymentReconcileStatusPending,
		RequestSummary: requestSummary,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := DB.Create(rec).Error; err != nil {
		return nil, err
	}
	return rec, nil
}

// MarkDeploymentReconciliationExternalFailed records an external provider failure for an intent record.
func MarkDeploymentReconciliationExternalFailed(reconcileID int, errMsg string) error {
	if reconcileID <= 0 {
		return nil
	}
	return DB.Model(&TenantDeploymentReconciliation{}).
		Where("id = ?", reconcileID).
		Updates(map[string]any{
			"status":        DeploymentReconcileStatusExternalFailed,
			"error_message": errMsg,
			"updated_at":    common.GetTimestamp(),
		}).Error
}

// MarkDeploymentReconciliationBindFailed records a local binding failure after external creation succeeded.
func MarkDeploymentReconciliationBindFailed(reconcileID int, externalID, errMsg string) error {
	if reconcileID <= 0 {
		return nil
	}
	return DB.Model(&TenantDeploymentReconciliation{}).
		Where("id = ?", reconcileID).
		Updates(map[string]any{
			"status":                 DeploymentReconcileStatusBindFailed,
			"external_deployment_id": strings.TrimSpace(externalID),
			"error_message":          errMsg,
			"updated_at":             common.GetTimestamp(),
		}).Error
}

func bindTenantDeploymentInTx(tx *gorm.DB, targetTenantID int, targetIsDefault bool, operatorUserID int, provider, externalID, resourceName string, reconcileID int, reconcileStatus string) (*TenantDeployment, error) {
	provider = normalizeDeploymentProvider(provider)
	externalID = strings.TrimSpace(externalID)
	resourceName = strings.TrimSpace(resourceName)
	if externalID == "" {
		return nil, errors.New("external_deployment_id is required")
	}
	now := common.GetTimestamp()

	var existing TenantDeployment
	err := lockForUpdate(tx).
		Where("provider = ? AND external_deployment_id = ?", provider, externalID).
		First(&existing).Error
	switch {
	case err == nil:
		if !matchesTenantID(existing.TenantID, targetTenantID, targetIsDefault) {
			return nil, ErrDeploymentBoundToAnotherTenant
		}
		updates := map[string]any{
			"tenant_id":  targetTenantID,
			"updated_at": now,
		}
		if resourceName != "" {
			updates["resource_name"] = resourceName
		}
		if err := tx.Model(&TenantDeployment{}).
			Where("provider = ? AND external_deployment_id = ?", provider, externalID).
			Updates(updates).Error; err != nil {
			return nil, err
		}
		existing.TenantID = targetTenantID
		if resourceName != "" {
			existing.ResourceName = resourceName
		}
		existing.UpdatedAt = now
	case errors.Is(err, gorm.ErrRecordNotFound):
		existing = TenantDeployment{
			Provider:             provider,
			ExternalDeploymentID: externalID,
			TenantID:             targetTenantID,
			CreatedBy:            operatorUserID,
			ResourceName:         resourceName,
			CreatedAt:            now,
			UpdatedAt:            now,
		}
		if err := tx.Create(&existing).Error; err != nil {
			return nil, err
		}
	default:
		return nil, err
	}

	if reconcileID > 0 {
		var rec TenantDeploymentReconciliation
		if err := lockForUpdate(tx).Where("id = ?", reconcileID).First(&rec).Error; err != nil {
			return nil, err
		}
		if resourceName == "" && rec.ResourceName != "" {
			if err := tx.Model(&TenantDeployment{}).
				Where("provider = ? AND external_deployment_id = ?", provider, externalID).
				Update("resource_name", rec.ResourceName).Error; err != nil {
				return nil, err
			}
			existing.ResourceName = rec.ResourceName
		}
		if err := tx.Model(&TenantDeploymentReconciliation{}).
			Where("id = ?", reconcileID).
			Updates(map[string]any{
				"tenant_id":              targetTenantID,
				"external_deployment_id": externalID,
				"status":                 reconcileStatus,
				"error_message":          "",
				"reconciled_by":          operatorUserID,
				"reconciled_at":          now,
				"updated_at":             now,
			}).Error; err != nil {
			return nil, err
		}
	}

	return &existing, nil
}

// BindTenantDeploymentWithReconcile binds a newly created external deployment to its tenant
// and marks the accompanying reconciliation intent record as bound.
func BindTenantDeploymentWithReconcile(tenantID, userID int, provider, externalID, resourceName string, reconcileID int) (*TenantDeployment, error) {
	effectiveTenantID, isDefault := resolveTenantFilterTarget(DB, tenantID)
	if effectiveTenantID <= 0 {
		return nil, errors.New("tenant is required")
	}
	var bound *TenantDeployment
	err := DB.Transaction(func(tx *gorm.DB) error {
		var txErr error
		bound, txErr = bindTenantDeploymentInTx(
			tx,
			effectiveTenantID,
			isDefault,
			userID,
			provider,
			externalID,
			resourceName,
			reconcileID,
			DeploymentReconcileStatusBound,
		)
		return txErr
	})
	if err != nil {
		return nil, err
	}
	return bound, nil
}

// BindExternalDeploymentToTenant is used by platform operators to reconcile an orphaned
// creation record or explicitly assign an existing external deployment ID to a tenant.
func BindExternalDeploymentToTenant(targetTenantID, operatorUserID int, provider, externalID, resourceName string, reconcileID int) (*TenantDeployment, *TenantDeploymentReconciliation, error) {
	provider = normalizeDeploymentProvider(provider)
	externalID = strings.TrimSpace(externalID)
	resourceName = strings.TrimSpace(resourceName)

	var bound *TenantDeployment
	var updatedReconcile *TenantDeploymentReconciliation

	err := DB.Transaction(func(tx *gorm.DB) error {
		var rec TenantDeploymentReconciliation
		if reconcileID > 0 {
			if err := lockForUpdate(tx).Where("id = ?", reconcileID).First(&rec).Error; err != nil {
				return err
			}
			if targetTenantID <= 0 {
				targetTenantID = rec.TenantID
			}
			if externalID == "" {
				externalID = strings.TrimSpace(rec.ExternalDeploymentID)
			}
			if resourceName == "" {
				resourceName = strings.TrimSpace(rec.ResourceName)
			}
			if rec.Provider != "" {
				provider = normalizeDeploymentProvider(rec.Provider)
			}
		}

		if targetTenantID <= 0 {
			defID, err := defaultTenantID(tx)
			if err != nil {
				return errors.New("target tenant is required")
			}
			targetTenantID = defID
		}

		var targetTenant Tenant
		if err := tx.Select("id", "slug").First(&targetTenant, targetTenantID).Error; err != nil {
			return err
		}
		isDefault := targetTenant.Slug == "default"

		var txErr error
		bound, txErr = bindTenantDeploymentInTx(
			tx,
			targetTenant.ID,
			isDefault,
			operatorUserID,
			provider,
			externalID,
			resourceName,
			reconcileID,
			DeploymentReconcileStatusReconciled,
		)
		if txErr != nil {
			return txErr
		}

		// When binding an existing external deployment without specifying reconcile_id,
		// also resolve any matching unresolved reconciliation rows for the same ID.
		if reconcileID == 0 {
			now := common.GetTimestamp()
			if err := tx.Model(&TenantDeploymentReconciliation{}).
				Where("provider = ? AND external_deployment_id = ? AND status IN ?",
					provider,
					externalID,
					[]string{DeploymentReconcileStatusPending, DeploymentReconcileStatusBindFailed},
				).
				Updates(map[string]any{
					"tenant_id":     targetTenant.ID,
					"status":        DeploymentReconcileStatusReconciled,
					"error_message": "",
					"reconciled_by": operatorUserID,
					"reconciled_at": now,
					"updated_at":    now,
				}).Error; err != nil {
				return err
			}
		}

		if reconcileID > 0 {
			if err := tx.First(&rec, reconcileID).Error; err != nil {
				return err
			}
			updatedReconcile = &rec
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return bound, updatedReconcile, nil
}

// ListDeploymentReconciliations lists reconciliation records for platform inspection.
func ListDeploymentReconciliations(tenantID int, status, provider string, offset, limit int) ([]TenantDeploymentReconciliation, int64, error) {
	query := DB.Model(&TenantDeploymentReconciliation{})
	if tenantID > 0 {
		query = query.Where("tenant_id = ?", tenantID)
	}
	if p := strings.TrimSpace(provider); p != "" {
		query = query.Where("provider = ?", p)
	}
	if s := strings.TrimSpace(status); s != "" {
		parts := strings.Split(s, ",")
		statuses := make([]string, 0, len(parts))
		for _, part := range parts {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				statuses = append(statuses, trimmed)
			}
		}
		if len(statuses) == 1 {
			query = query.Where("status = ?", statuses[0])
		} else if len(statuses) > 1 {
			query = query.Where("status IN ?", statuses)
		}
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var items []TenantDeploymentReconciliation
	if limit > 0 {
		query = query.Offset(offset).Limit(limit)
	}
	if err := query.Order("id desc").Find(&items).Error; err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// GetDeploymentReconciliationByID loads one reconciliation record by primary key.
func GetDeploymentReconciliationByID(id int) (*TenantDeploymentReconciliation, error) {
	var rec TenantDeploymentReconciliation
	if err := DB.First(&rec, id).Error; err != nil {
		return nil, err
	}
	return &rec, nil
}

// DismissDeploymentReconciliation marks an unresolved reconciliation record as dismissed.
func DismissDeploymentReconciliation(reconcileID, operatorUserID int) (*TenantDeploymentReconciliation, error) {
	if reconcileID <= 0 {
		return nil, errors.New("reconcile_id is required")
	}
	now := common.GetTimestamp()
	if err := DB.Model(&TenantDeploymentReconciliation{}).
		Where("id = ?", reconcileID).
		Updates(map[string]any{
			"status":        DeploymentReconcileStatusDismissed,
			"reconciled_by": operatorUserID,
			"reconciled_at": now,
			"updated_at":    now,
		}).Error; err != nil {
		return nil, err
	}
	return GetDeploymentReconciliationByID(reconcileID)
}

// AutoReconcileDeployments matches unresolved reconciliation records against external
// deployments and binds unique matches to their recorded tenants.
func AutoReconcileDeployments(operatorUserID int, provider string, candidates []ExternalDeploymentCandidate) (*AutoReconcileResult, error) {
	provider = normalizeDeploymentProvider(provider)
	var records []TenantDeploymentReconciliation
	if err := DB.Where("provider = ? AND status IN ?", provider, []string{DeploymentReconcileStatusBindFailed, DeploymentReconcileStatusPending}).
		Order("id asc").
		Find(&records).Error; err != nil {
		return nil, err
	}

	var existingBindings []TenantDeployment
	if err := DB.Where("provider = ?", provider).Find(&existingBindings).Error; err != nil {
		return nil, err
	}
	boundIDs := make(map[string]struct{}, len(existingBindings))
	for _, b := range existingBindings {
		boundIDs[b.ExternalDeploymentID] = struct{}{}
	}

	byID := make(map[string]ExternalDeploymentCandidate, len(candidates))
	byName := make(map[string][]ExternalDeploymentCandidate)
	for _, cand := range candidates {
		id := strings.TrimSpace(cand.ExternalDeploymentID)
		name := strings.TrimSpace(cand.ResourceName)
		if id == "" {
			continue
		}
		item := ExternalDeploymentCandidate{ExternalDeploymentID: id, ResourceName: name}
		byID[id] = item
		if name != "" {
			byName[name] = append(byName[name], item)
		}
	}

	result := &AutoReconcileResult{
		ReconciledIDs: make([]int, 0),
		Bindings:      make([]TenantDeployment, 0),
		Skipped:       make([]AutoReconcileSkippedItem, 0),
	}

	for _, rec := range records {
		extID := strings.TrimSpace(rec.ExternalDeploymentID)
		resName := strings.TrimSpace(rec.ResourceName)

		if extID == "" {
			if resName == "" {
				result.Skipped = append(result.Skipped, AutoReconcileSkippedItem{
					ReconcileID:  rec.ID,
					TenantID:     rec.TenantID,
					ResourceName: rec.ResourceName,
					Reason:       "missing external_deployment_id and resource_name",
				})
				continue
			}
			var unboundMatches []ExternalDeploymentCandidate
			for _, cand := range byName[resName] {
				if _, alreadyBound := boundIDs[cand.ExternalDeploymentID]; !alreadyBound {
					unboundMatches = append(unboundMatches, cand)
				}
			}
			if len(unboundMatches) != 1 {
				reason := "no matching unbound external deployment found"
				if len(unboundMatches) > 1 {
					reason = "multiple unbound external deployments share this resource_name"
				}
				result.Skipped = append(result.Skipped, AutoReconcileSkippedItem{
					ReconcileID:  rec.ID,
					TenantID:     rec.TenantID,
					ResourceName: rec.ResourceName,
					Reason:       reason,
				})
				continue
			}
			extID = unboundMatches[0].ExternalDeploymentID
		} else if len(byID) > 0 {
			if cand, ok := byID[extID]; ok && cand.ResourceName != "" && resName == "" {
				resName = cand.ResourceName
			}
		}

		bound, _, err := BindExternalDeploymentToTenant(rec.TenantID, operatorUserID, provider, extID, resName, rec.ID)
		if err != nil {
			result.Skipped = append(result.Skipped, AutoReconcileSkippedItem{
				ReconcileID:          rec.ID,
				TenantID:             rec.TenantID,
				ResourceName:         rec.ResourceName,
				ExternalDeploymentID: extID,
				Reason:               err.Error(),
			})
			continue
		}
		boundIDs[bound.ExternalDeploymentID] = struct{}{}
		result.ReconciledCount++
		result.ReconciledIDs = append(result.ReconciledIDs, rec.ID)
		result.Bindings = append(result.Bindings, *bound)
	}

	return result, nil
}
