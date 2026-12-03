package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTenantNoticeSettingsAndPublicRead(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}, &model.User{}, &model.Log{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
	operator := model.User{Username: "root", Role: common.RoleRootUser, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&operator).Error)
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })
	defaultTenant := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	a := model.Tenant{Slug: "a", Name: "A", Status: common.UserStatusEnabled}
	b := model.Tenant{Slug: "b", Name: "B", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&a).Error)
	require.NoError(t, db.Create(&b).Error)
	router := gin.New()
	router.PUT("/api/option/", func(c *gin.Context) {
		c.Set("tenant_scope", middleware.TenantScope{Tenant: a, Role: common.RoleRootUser})
		UpdateOption(c)
	})
	router.GET("/api/notice", GetNotice)
	router.PUT("/legacy", UpdateOption)
	router.GET("/legacy", GetOptions)
	request := httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"Notice","value":"hello A"}`))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"success":true`)
	for _, tc := range []struct{ slug, expected string }{{"a", "hello A"}, {"b", ""}} {
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/notice?tenant="+tc.slug, nil))
		require.Equal(t, http.StatusOK, response.Code)
		assert.JSONEq(t, `{"success":true,"message":"","data":"`+tc.expected+`"}`, response.Body.String())
	}
	request = httptest.NewRequest(http.MethodPut, "/legacy", strings.NewReader(`{"key":"Notice","value":"legacy"}`))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/notice", nil))
	assert.Contains(t, response.Body.String(), "legacy")
	common.OptionMapRWMutex.Lock()
	oldOptions := common.OptionMap
	common.OptionMap = map[string]string{"Notice": "old global value", "SystemName": "platform"}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
	})
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/legacy", nil))
	assert.Contains(t, response.Body.String(), `"key":"Notice","value":"legacy"`)
	assert.Contains(t, response.Body.String(), `"key":"SystemName","value":"platform"`)
	request = httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"SystemName","value":"bad"}`))
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	assert.Equal(t, http.StatusBadRequest, response.Code)
}

func setupDefaultTenantOptionsTest(t *testing.T) {
	t.Helper()
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}))
	require.NoError(t, db.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
}

func fetchOptionValues(t *testing.T, router *gin.Engine, method, url, body string) (int, map[string]string) {
	t.Helper()
	var request *http.Request
	if body == "" {
		request = httptest.NewRequest(method, url, nil)
	} else {
		request = httptest.NewRequest(method, url, strings.NewReader(body))
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Success bool           `json:"success"`
		Data    []model.Option `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Success, response.Body.String())
	values := map[string]string{}
	for _, option := range payload.Data {
		values[option.Key] = option.Value
	}
	return response.Code, values
}

func TestOptionScopeSplitBetweenPlatformAndTenant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}, &model.User{}, &model.Log{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
	operator := model.User{Username: "root", Role: common.RoleRootUser, Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&operator).Error)
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })
	defaultTenant := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	a := model.Tenant{Slug: "a", Name: "A", Status: common.UserStatusEnabled}
	b := model.Tenant{Slug: "b", Name: "B", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&a).Error)
	require.NoError(t, db.Create(&b).Error)
	common.OptionMapRWMutex.Lock()
	oldOptions := common.OptionMap
	common.OptionMap = map[string]string{"SystemName": "platform", "GroupRatio": `{"default":2}`, "Notice": "old global value"}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
	})
	model.CaptureTenantOptionDefaults()

	router := gin.New()
	withOperator := func(h gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set("id", operator.Id)
			c.Set("role", common.RoleRootUser)
			c.Set("username", operator.Username)
			h(c)
		}
	}
	tenantHandler := func(h gin.HandlerFunc) gin.HandlerFunc {
		return withOperator(func(c *gin.Context) {
			target := a
			if c.Query("tenant") == b.Slug {
				target = b
			}
			c.Set("tenant_scope", middleware.TenantScope{Tenant: target, Role: common.RoleRootUser})
			h(c)
		})
	}
	router.PUT("/api/option/", tenantHandler(UpdateOption))
	router.GET("/api/option/", tenantHandler(GetOptions))
	router.GET("/legacy", GetOptions)
	router.PUT("/legacy", withOperator(UpdateOption))
	router.GET("/platform", func(c *gin.Context) {
		c.Request.URL.RawQuery = "scope=platform"
		GetOptions(c)
	})
	router.PUT("/platform", withOperator(func(c *gin.Context) {
		c.Request.URL.RawQuery = "scope=platform"
		UpdateOption(c)
	}))

	// A tenant scope stores and serves only classified tenant settings.
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"GroupRatio","value":"{\"default\":0}"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"success":true`)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"SystemName","value":"bad"}`)))
	assert.Equal(t, http.StatusBadRequest, response.Code)

	_, values := fetchOptionValues(t, router, http.MethodGet, "/api/option/?tenant=a", "")
	assert.JSONEq(t, `{"default":0}`, values["GroupRatio"])
	assert.NotContains(t, values, "SystemName")

	// Tenant B and the legacy entry keep their own values.
	_, values = fetchOptionValues(t, router, http.MethodGet, "/api/option/?tenant=b", "")
	assert.JSONEq(t, `{"default":2}`, values["GroupRatio"])
	_, values = fetchOptionValues(t, router, http.MethodGet, "/legacy", "")
	assert.JSONEq(t, `{"default":2}`, values["GroupRatio"])
	assert.Equal(t, "platform", values["SystemName"])

	// The platform scope lists and accepts only platform settings.
	_, values = fetchOptionValues(t, router, http.MethodGet, "/platform", "")
	assert.Equal(t, "platform", values["SystemName"])
	assert.NotContains(t, values, "GroupRatio")
	assert.NotContains(t, values, "Notice")

	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/platform", strings.NewReader(`{"key":"GroupRatio","value":"{\"default\":9}"}`)))
	assert.Equal(t, http.StatusBadRequest, response.Code)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/platform", strings.NewReader(`{"key":"SystemName","value":"renamed"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "renamed", common.OptionMap["SystemName"])

	// Legacy unscoped writes of tenant settings land on the default tenant.
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/legacy", strings.NewReader(`{"key":"GroupRatio","value":"{\"default\":3}"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	defaultValues, err := model.TenantOptions(defaultTenant.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"default":3}`, defaultValues["GroupRatio"])
	tenantAValues, err := model.TenantOptions(a.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"default":0}`, tenantAValues["GroupRatio"])

	// A node option refresh must not pull tenant values into the platform scope.
	require.NoError(t, model.LoadOptionsFromDatabase())
	assert.JSONEq(t, `{"default":3}`, common.OptionMap["GroupRatio"])
	assert.Equal(t, "renamed", common.OptionMap["SystemName"])
}

func fetchStatusData(t *testing.T, router *gin.Engine, url string) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Success, response.Body.String())
	return payload.Data
}

func TestStatusServesTenantContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
	a := model.Tenant{Slug: "a", Name: "A", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&a).Error)
	require.NoError(t, model.UpdateTenantOption(a.ID, "HeaderNavModules", `{"home":false}`))
	require.NoError(t, model.UpdateTenantOption(a.ID, "console_setting.announcements", `[{"content":"A only","publishDate":"2026-07-20T00:00:00Z","type":"warning"}]`))
	require.NoError(t, model.UpdateTenantOption(a.ID, "console_setting.announcements_enabled", "true"))
	common.OptionMapRWMutex.Lock()
	oldOptions := common.OptionMap
	common.OptionMap = map[string]string{"HeaderNavModules": `{"home":true}`}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
	})
	model.CaptureTenantOptionDefaults()

	router := gin.New()
	router.GET("/api/status", GetStatus)
	data := fetchStatusData(t, router, "/api/status?tenant=a")
	assert.JSONEq(t, `{"home":false}`, data["HeaderNavModules"].(string))
	announcements := data["announcements"].([]any)
	require.Len(t, announcements, 1)
	assert.Equal(t, "A only", announcements[0].(map[string]any)["content"])

	data = fetchStatusData(t, router, "/api/status")
	assert.JSONEq(t, `{"home":true}`, data["HeaderNavModules"].(string))
	assert.Empty(t, data["announcements"])
}
