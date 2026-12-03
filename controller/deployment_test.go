package controller

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/ionet"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupTenantDeploymentTestEnv(t *testing.T, externalHandler http.HandlerFunc) (*gorm.DB, model.Tenant, model.Tenant, model.User, model.User) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Tenant{},
		&model.TenantMembership{},
		&model.User{},
		&model.TenantDeployment{},
		&model.TenantDeploymentReconciliation{},
	))

	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })

	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })

	common.OptionMapRWMutex.Lock()
	var oldOptions map[string]string
	if common.OptionMap != nil {
		oldOptions = make(map[string]string, len(common.OptionMap))
		for k, v := range common.OptionMap {
			oldOptions[k] = v
		}
	} else {
		common.OptionMap = make(map[string]string)
	}
	common.OptionMap["model_deployment.ionet.enabled"] = "true"
	common.OptionMap["model_deployment.ionet.api_key"] = "test-ionet-key"
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
		model.CaptureTenantOptionDefaults()
	})

	defaultTenant := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	tenantA := model.Tenant{Slug: "tenant-a", Name: "Tenant A", Status: common.UserStatusEnabled}
	tenantB := model.Tenant{Slug: "tenant-b", Name: "Tenant B", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	require.NoError(t, db.Create(&tenantA).Error)
	require.NoError(t, db.Create(&tenantB).Error)

	rootUser := model.User{Username: "platform-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AffCode: "aff-root"}
	adminA := model.User{Username: "admin-a", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, AffCode: "aff-admin-a"}
	require.NoError(t, db.Create(&rootUser).Error)
	require.NoError(t, db.Create(&adminA).Error)

	server := httptest.NewServer(externalHandler)
	t.Cleanup(server.Close)

	oldClientFactory := newIoClient
	oldEnterpriseFactory := newIoEnterpriseClient
	factory := func(apiKey string) *ionet.Client {
		client := ionet.NewEnterpriseClient(apiKey)
		client.BaseURL = server.URL
		return client
	}
	newIoClient = factory
	newIoEnterpriseClient = factory
	t.Cleanup(func() {
		newIoClient = oldClientFactory
		newIoEnterpriseClient = oldEnterpriseFactory
	})

	return db, tenantA, tenantB, rootUser, adminA
}

func newTenantDeploymentRouter(tenantA, tenantB model.Tenant, rootUser, adminA model.User) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		switch c.Query("tenant") {
		case tenantA.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: tenantA, Role: common.RoleAdminUser})
		case tenantB.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: tenantB, Role: common.RoleAdminUser})
		}
		if c.GetHeader("X-Test-Actor") == "root" {
			c.Set("id", rootUser.Id)
			c.Set("role", rootUser.Role)
		} else {
			c.Set("id", adminA.Id)
			c.Set("role", adminA.Role)
		}
		c.Next()
	})
	r.Use(middleware.RejectUnmigratedTenantRoutes())

	requireRootRole := func(c *gin.Context) {
		if c.GetInt("role") < common.RoleRootUser {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "message": "root required"})
			return
		}
		c.Next()
	}
	requireAdminRole := func(c *gin.Context) {
		role := c.GetInt("role")
		if raw, ok := c.Get("tenant_scope"); ok {
			role = raw.(middleware.TenantScope).Role
		}
		if role < common.RoleAdminUser {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"success": false, "message": "admin required"})
			return
		}
		c.Next()
	}

	r.GET("/api/tenants/deployments/reconciliations", requireRootRole, ListDeploymentReconciliations)
	r.POST("/api/tenants/deployments/reconcile", requireRootRole, ReconcileTenantDeployment)
	r.POST("/api/tenants/deployments/reconcile/auto", requireRootRole, AutoReconcileTenantDeployments)

	dep := r.Group("/api/deployments")
	dep.Use(requireAdminRole)
	{
		dep.GET("/settings", GetModelDeploymentSettings)
		dep.GET("/", GetAllDeployments)
		dep.GET("/search", SearchDeployments)
		dep.POST("/", CreateDeployment)
		dep.GET("/:id", GetDeployment)
		dep.GET("/:id/logs", GetDeploymentLogs)
		dep.GET("/:id/containers", ListDeploymentContainers)
		dep.GET("/:id/containers/:container_id", GetContainerDetails)
		dep.PUT("/:id", UpdateDeployment)
		dep.PUT("/:id/name", UpdateDeploymentName)
		dep.POST("/:id/extend", ExtendDeployment)
		dep.DELETE("/:id", DeleteDeployment)
	}
	return r
}

func doJSONRequest(t *testing.T, router *gin.Engine, method, path, body, actor string) *httptest.ResponseRecorder {
	t.Helper()
	var reqBody *bytes.Reader
	if body == "" {
		reqBody = bytes.NewReader(nil)
	} else {
		reqBody = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, reqBody)
	req.Header.Set("Content-Type", "application/json")
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestTenantDeploymentIsolationAndReconciliation(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	externalDeployments := []map[string]any{
		{"id": "dep-a1", "name": "alpha-one", "status": "running", "hardware_quantity": 1, "hardware_name": "H100", "brand_name": "NVIDIA", "compute_minutes_remaining": 60, "created_at": now},
		{"id": "dep-a2", "name": "alpha-two", "status": "completed", "hardware_quantity": 2, "hardware_name": "H100", "brand_name": "NVIDIA", "compute_minutes_remaining": 0, "created_at": now},
		{"id": "dep-b1", "name": "beta-one", "status": "running", "hardware_quantity": 1, "hardware_name": "A100", "brand_name": "NVIDIA", "compute_minutes_remaining": 120, "created_at": now},
		{"id": "dep-a3", "name": "alpha-three", "status": "running", "hardware_quantity": 1, "hardware_name": "H100", "brand_name": "NVIDIA", "compute_minutes_remaining": 90, "created_at": now},
	}
	var externalSingleCalls int

	_, tenantA, tenantB, rootUser, adminA := setupTenantDeploymentTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/deployments":
			page := 1
			if p := r.URL.Query().Get("page"); p == "2" {
				page = 2
			}
			// Simulate external pagination with 2 items per page.
			items := externalDeployments
			if page == 1 && len(items) > 2 {
				items = items[:2]
			} else if page == 2 && len(items) > 2 {
				items = items[2:]
			} else {
				items = nil
			}
			payload, _ := common.Marshal(map[string]any{
				"data": map[string]any{
					"deployments": items,
					"total":       len(externalDeployments),
				},
			})
			_, _ = w.Write(payload)
		case r.Method == http.MethodPost && r.URL.Path == "/deploy":
			_, _ = w.Write([]byte(`{"deployment_id":"dep-new-1","status":"deployment requested"}`))
		case strings.HasPrefix(r.URL.Path, "/deployment/"):
			externalSingleCalls++
			id := strings.TrimPrefix(r.URL.Path, "/deployment/")
			id = strings.Split(id, "/")[0]
			payload, _ := common.Marshal(map[string]any{
				"data": map[string]any{
					"id":     id,
					"status": "running",
				},
			})
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	router := newTenantDeploymentRouter(tenantA, tenantB, rootUser, adminA)

	// 1. Bind existing external deployment IDs to Tenant A and Tenant B.
	for _, item := range []struct {
		tenantID int
		extID    string
		name     string
	}{
		{tenantA.ID, "dep-a1", "alpha-one"},
		{tenantA.ID, "dep-a2", "alpha-two"},
		{tenantA.ID, "dep-a3", "alpha-three"},
		{tenantB.ID, "dep-b1", "beta-one"},
	} {
		body := fmt.Sprintf(`{"tenant_id":%d,"external_deployment_id":%q,"resource_name":%q}`, item.tenantID, item.extID, item.name)
		res := doJSONRequest(t, router, http.MethodPost, "/api/tenants/deployments/reconcile", body, "root")
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	}

	// Re-binding an already bound deployment to another tenant must be rejected.
	conflictRes := doJSONRequest(t, router, http.MethodPost, "/api/tenants/deployments/reconcile",
		fmt.Sprintf(`{"tenant_id":%d,"external_deployment_id":"dep-a1"}`, tenantB.ID), "root")
	assert.Equal(t, http.StatusConflict, conflictRes.Code)

	// Non-root cannot access platform reconciliation endpoint.
	nonRootRes := doJSONRequest(t, router, http.MethodGet, "/api/tenants/deployments/reconciliations", "", "admin")
	assert.Equal(t, http.StatusForbidden, nonRootRes.Code)

	// 2. List & paginate from Tenant A: total=3, page_size=2 returns 2 on page 1 and 1 on page 2.
	listA1 := doJSONRequest(t, router, http.MethodGet, "/api/deployments/?tenant=tenant-a&p=1&page_size=2", "", "admin")
	require.Equal(t, http.StatusOK, listA1.Code, listA1.Body.String())
	var listA1Payload struct {
		Success bool `json:"success"`
		Data    struct {
			Total        int              `json:"total"`
			Items        []map[string]any `json:"items"`
			StatusCounts map[string]int64 `json:"status_counts"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(listA1.Body.Bytes(), &listA1Payload))
	assert.True(t, listA1Payload.Success)
	assert.Equal(t, 3, listA1Payload.Data.Total)
	assert.Len(t, listA1Payload.Data.Items, 2)
	assert.Equal(t, int64(3), listA1Payload.Data.StatusCounts["all"])
	assert.Equal(t, int64(2), listA1Payload.Data.StatusCounts["running"])
	assert.Equal(t, int64(1), listA1Payload.Data.StatusCounts["completed"])

	listA2 := doJSONRequest(t, router, http.MethodGet, "/api/deployments/?tenant=tenant-a&p=2&page_size=2", "", "admin")
	require.Equal(t, http.StatusOK, listA2.Code)
	var listA2Payload struct {
		Data struct {
			Total int              `json:"total"`
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(listA2.Body.Bytes(), &listA2Payload))
	assert.Equal(t, 3, listA2Payload.Data.Total)
	assert.Len(t, listA2Payload.Data.Items, 1)

	// Search from Tenant B must not return Tenant A's deployments.
	searchB := doJSONRequest(t, router, http.MethodGet, "/api/deployments/search?tenant=tenant-b&keyword=alpha", "", "admin")
	require.Equal(t, http.StatusOK, searchB.Code)
	assert.Contains(t, searchB.Body.String(), `"total":0`)

	// 3. Cross-tenant operations from Tenant B on Tenant A's deployment must be rejected before external calls.
	beforeCalls := externalSingleCalls
	crossTenantOps := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/deployments/dep-a1?tenant=tenant-b", ""},
		{http.MethodGet, "/api/deployments/dep-a1/logs?tenant=tenant-b&container_id=c1", ""},
		{http.MethodGet, "/api/deployments/dep-a1/containers?tenant=tenant-b", ""},
		{http.MethodGet, "/api/deployments/dep-a1/containers/c1?tenant=tenant-b", ""},
		{http.MethodPut, "/api/deployments/dep-a1?tenant=tenant-b", `{}`},
		{http.MethodPut, "/api/deployments/dep-a1/name?tenant=tenant-b", `{"name":"hijack"}`},
		{http.MethodPost, "/api/deployments/dep-a1/extend?tenant=tenant-b", `{"duration_hours":1}`},
		{http.MethodDelete, "/api/deployments/dep-a1?tenant=tenant-b", ""},
	}
	for _, op := range crossTenantOps {
		res := doJSONRequest(t, router, op.method, op.path, op.body, "admin")
		assert.Equal(t, http.StatusForbidden, res.Code, op.method+" "+op.path)
	}
	assert.Equal(t, beforeCalls, externalSingleCalls, "cross-tenant requests must not hit external API")

	// Tenant A can access its own deployment.
	getA := doJSONRequest(t, router, http.MethodGet, "/api/deployments/dep-a1?tenant=tenant-a", "", "admin")
	require.Equal(t, http.StatusOK, getA.Code, getA.Body.String())
}

func TestCreateDeploymentBindingAndReconciliationRecovery(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	createCount := 0
	var externalItems []map[string]any

	_, tenantA, tenantB, rootUser, adminA := setupTenantDeploymentTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/deploy":
			createCount++
			id := fmt.Sprintf("dep-created-%d", createCount)
			name := fmt.Sprintf("created-%d", createCount)
			externalItems = append(externalItems, map[string]any{
				"id":                        id,
				"name":                      name,
				"status":                    "running",
				"hardware_quantity":         1,
				"hardware_name":             "H100",
				"brand_name":                "NVIDIA",
				"compute_minutes_remaining": 60,
				"created_at":                now,
			})
			payload, _ := common.Marshal(map[string]any{
				"deployment_id": id,
				"status":        "deployment requested",
			})
			_, _ = w.Write(payload)
		case r.Method == http.MethodGet && r.URL.Path == "/deployments":
			payload, _ := common.Marshal(map[string]any{
				"data": map[string]any{
					"deployments": externalItems,
					"total":       len(externalItems),
				},
			})
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	router := newTenantDeploymentRouter(tenantA, tenantB, rootUser, adminA)
	createPayload := `{"resource_private_name":"created-1","duration_hours":1,"gpus_per_container":1,"hardware_id":1,"location_ids":[1],"container_config":{"replica_count":1},"registry_config":{"image_url":"nginx:latest","registry_secret":"super-secret"}}`

	// 1. Normal creation records tenant ownership and marks reconciliation as bound.
	resOK := doJSONRequest(t, router, http.MethodPost, "/api/deployments/?tenant=tenant-a", createPayload, "admin")
	require.Equal(t, http.StatusOK, resOK.Code, resOK.Body.String())
	owned, err := model.GetTenantDeploymentForTenant(model.DeploymentProviderIoNet, "dep-created-1", tenantA.ID, false)
	require.NoError(t, err)
	assert.Equal(t, tenantA.ID, owned.TenantID)

	// 2. Simulate local binding failure after external creation succeeds.
	oldBinder := bindTenantDeploymentWithReconcile
	bindTenantDeploymentWithReconcile = func(int, int, string, string, string, int) (*model.TenantDeployment, error) {
		return nil, errors.New("simulated local db failure")
	}
	t.Cleanup(func() { bindTenantDeploymentWithReconcile = oldBinder })

	createPayload2 := `{"resource_private_name":"created-2","duration_hours":1,"gpus_per_container":1,"hardware_id":1,"location_ids":[1],"container_config":{"replica_count":1},"registry_config":{"image_url":"nginx:latest"}}`
	resFail := doJSONRequest(t, router, http.MethodPost, "/api/deployments/?tenant=tenant-b", createPayload2, "admin")
	require.Equal(t, http.StatusInternalServerError, resFail.Code, resFail.Body.String())
	assert.Contains(t, resFail.Body.String(), "dep-created-2")

	// Before reconciliation, Tenant B cannot see dep-created-2.
	listB := doJSONRequest(t, router, http.MethodGet, "/api/deployments/?tenant=tenant-b", "", "admin")
	require.Equal(t, http.StatusOK, listB.Code)
	assert.Contains(t, listB.Body.String(), `"total":0`)

	// Platform root inspects bind_failed reconciliations (request_summary must not leak secrets).
	reconcileList := doJSONRequest(t, router, http.MethodGet, "/api/tenants/deployments/reconciliations?status=bind_failed", "", "root")
	require.Equal(t, http.StatusOK, reconcileList.Code, reconcileList.Body.String())
	assert.Contains(t, reconcileList.Body.String(), "dep-created-2")
	assert.NotContains(t, reconcileList.Body.String(), "super-secret")

	// Auto-reconcile matches bind_failed record to Tenant B.
	bindTenantDeploymentWithReconcile = oldBinder
	autoRes := doJSONRequest(t, router, http.MethodPost, "/api/tenants/deployments/reconcile/auto", `{}`, "root")
	require.Equal(t, http.StatusOK, autoRes.Code, autoRes.Body.String())
	assert.Contains(t, autoRes.Body.String(), `"reconciled_count":1`)

	// After reconciliation, Tenant B sees dep-created-2 in its list.
	listBAfter := doJSONRequest(t, router, http.MethodGet, "/api/deployments/?tenant=tenant-b", "", "admin")
	require.Equal(t, http.StatusOK, listBAfter.Code, listBAfter.Body.String())
	assert.Contains(t, listBAfter.Body.String(), `"total":1`)
	assert.Contains(t, listBAfter.Body.String(), "dep-created-2")
}
