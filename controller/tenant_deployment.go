package controller

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/ionet"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func ListDeploymentReconciliations(c *gin.Context) {
	pageInfo := common.GetPageQuery(c)

	var tenantID int
	if rawTenantID := strings.TrimSpace(c.Query("tenant_id")); rawTenantID != "" {
		parsed, err := strconv.Atoi(rawTenantID)
		if err != nil || parsed <= 0 {
			common.ApiErrorMsg(c, "invalid tenant_id")
			return
		}
		tenantID = parsed
	}

	status := strings.TrimSpace(c.Query("status"))
	provider := strings.TrimSpace(c.Query("provider"))

	items, total, err := model.ListDeploymentReconciliations(
		tenantID,
		status,
		provider,
		pageInfo.GetStartIdx(),
		pageInfo.GetPageSize(),
	)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	common.ApiSuccess(c, gin.H{
		"items":     items,
		"total":     total,
		"page":      pageInfo.GetPage(),
		"page_size": pageInfo.GetPageSize(),
	})
}

func ReconcileTenantDeployment(c *gin.Context) {
	var req struct {
		ReconcileID          int    `json:"reconcile_id"`
		TenantID             int    `json:"tenant_id"`
		Provider             string `json:"provider"`
		ExternalDeploymentID string `json:"external_deployment_id"`
		ResourceName         string `json:"resource_name"`
		Action               string `json:"action"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, err)
		return
	}

	operatorUserID := c.GetInt("id")
	if strings.EqualFold(strings.TrimSpace(req.Action), "dismiss") {
		if req.ReconcileID <= 0 {
			common.ApiErrorMsg(c, "reconcile_id is required to dismiss")
			return
		}
		rec, err := model.DismissDeploymentReconciliation(req.ReconcileID, operatorUserID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"success": false,
					"message": "reconciliation record not found",
				})
				return
			}
			common.ApiError(c, err)
			return
		}
		common.ApiSuccess(c, gin.H{
			"reconciliation": rec,
		})
		return
	}

	if req.ReconcileID <= 0 && strings.TrimSpace(req.ExternalDeploymentID) == "" {
		common.ApiErrorMsg(c, "reconcile_id or external_deployment_id is required")
		return
	}

	binding, reconciliation, err := model.BindExternalDeploymentToTenant(
		req.TenantID,
		operatorUserID,
		req.Provider,
		req.ExternalDeploymentID,
		req.ResourceName,
		req.ReconcileID,
	)
	if err != nil {
		switch {
		case errors.Is(err, model.ErrDeploymentBoundToAnotherTenant):
			c.AbortWithStatusJSON(http.StatusConflict, gin.H{
				"success": false,
				"message": err.Error(),
			})
		case errors.Is(err, gorm.ErrRecordNotFound):
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
				"success": false,
				"message": "reconciliation or tenant record not found",
			})
		default:
			common.ApiError(c, err)
		}
		return
	}

	common.ApiSuccess(c, gin.H{
		"binding":        binding,
		"reconciliation": reconciliation,
	})
}

func fetchAllExternalDeploymentCandidates(client *ionet.Client) ([]model.ExternalDeploymentCandidate, error) {
	const (
		pageSize = 100
		maxPages = 100
	)
	var candidates []model.ExternalDeploymentCandidate
	seen := make(map[string]struct{})
	fetched := 0

	for page := 1; page <= maxPages; page++ {
		dl, err := client.ListDeployments(&ionet.ListDeploymentsOptions{
			Page:      page,
			PageSize:  pageSize,
			SortBy:    "created_at",
			SortOrder: "desc",
		})
		if err != nil {
			return nil, err
		}
		if dl == nil || len(dl.Deployments) == 0 {
			break
		}
		for _, d := range dl.Deployments {
			id := strings.TrimSpace(d.ID)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			candidates = append(candidates, model.ExternalDeploymentCandidate{
				ExternalDeploymentID: id,
				ResourceName:         strings.TrimSpace(d.Name),
			})
		}
		fetched += len(dl.Deployments)
		if dl.Total > 0 && fetched >= dl.Total {
			break
		}
	}
	return candidates, nil
}

func AutoReconcileTenantDeployments(c *gin.Context) {
	var req struct {
		Provider   string                              `json:"provider"`
		Candidates []model.ExternalDeploymentCandidate `json:"candidates"`
	}

	rawBody, err := c.GetRawData()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := common.Unmarshal(rawBody, &req); err != nil {
			common.ApiErrorMsg(c, "invalid request payload")
			return
		}
	}

	candidates := req.Candidates
	if len(candidates) == 0 {
		client, ok := getIoEnterpriseClient(c)
		if !ok {
			return
		}
		fetched, err := fetchAllExternalDeploymentCandidates(client)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		candidates = fetched
	}

	result, err := model.AutoReconcileDeployments(c.GetInt("id"), req.Provider, candidates)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	common.ApiSuccess(c, result)
}
