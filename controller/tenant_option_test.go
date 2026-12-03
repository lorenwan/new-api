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
	common.OptionMap = map[string]string{"SystemName": "platform", "HeaderNavModules": `{"home":true}`, "Notice": "old global value"}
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
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"HeaderNavModules","value":"{\"home\":false}"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), `"success":true`)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"SystemName","value":"bad"}`)))
	assert.Equal(t, http.StatusBadRequest, response.Code)
	// Merchant settings stay platform-scoped until their consumers read
	// per-tenant values, so a tenant cannot save them; pricing settings are now
	// isolated per tenant.
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/option/?tenant=a", strings.NewReader(`{"key":"PayAddress","value":"pay-a"}`)))
	assert.Equal(t, http.StatusBadRequest, response.Code)

	_, values := fetchOptionValues(t, router, http.MethodGet, "/api/option/?tenant=a", "")
	assert.JSONEq(t, `{"home":false}`, values["HeaderNavModules"])
	assert.NotContains(t, values, "SystemName")
	assert.NotContains(t, values, "PayAddress")

	// Tenant B and the legacy entry keep their own values.
	_, values = fetchOptionValues(t, router, http.MethodGet, "/api/option/?tenant=b", "")
	assert.JSONEq(t, `{"home":true}`, values["HeaderNavModules"])
	_, values = fetchOptionValues(t, router, http.MethodGet, "/legacy", "")
	assert.JSONEq(t, `{"home":true}`, values["HeaderNavModules"])
	assert.Equal(t, "platform", values["SystemName"])

	// The platform scope lists and accepts only platform settings.
	_, values = fetchOptionValues(t, router, http.MethodGet, "/platform", "")
	assert.Equal(t, "platform", values["SystemName"])
	assert.NotContains(t, values, "HeaderNavModules")
	assert.NotContains(t, values, "Notice")

	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/platform", strings.NewReader(`{"key":"HeaderNavModules","value":"{\"home\":9}"}`)))
	assert.Equal(t, http.StatusBadRequest, response.Code)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/platform", strings.NewReader(`{"key":"SystemName","value":"renamed"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "renamed", common.OptionMap["SystemName"])

	// Legacy unscoped writes of tenant settings land on the default tenant.
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/legacy", strings.NewReader(`{"key":"HeaderNavModules","value":"{\"home\":true,\"chat\":true}"}`)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	defaultValues, err := model.TenantOptions(defaultTenant.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"home":true,"chat":true}`, defaultValues["HeaderNavModules"])
	tenantAValues, err := model.TenantOptions(a.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"home":false}`, tenantAValues["HeaderNavModules"])

	// A node option refresh must not pull tenant values into the platform scope.
	require.NoError(t, model.LoadOptionsFromDatabase())
	assert.JSONEq(t, `{"home":true,"chat":true}`, common.OptionMap["HeaderNavModules"])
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

func fetchNoticeData(t *testing.T, router *gin.Engine, url string) string {
	t.Helper()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, url, nil))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Success bool   `json:"success"`
		Data    string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &payload))
	require.True(t, payload.Success, response.Body.String())
	return payload.Data
}

// Module visibility has no built-in option entry, so a tenant without its own
// configuration must serve the program built-in defaults instead of falling
// back to the default tenant's backfilled customization.
func TestStatusTenantModuleVisibilityStartsFromProgramDefaults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
	defaultTenant := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	b := model.Tenant{Slug: "b", Name: "B", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&b).Error)
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })

	// Startup order: built-ins are captured before stored options load, and
	// module visibility only enters the option map through a later save.
	common.OptionMapRWMutex.Lock()
	oldOptions := common.OptionMap
	common.OptionMap = map[string]string{"Notice": "", "SystemName": "platform"}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptions
		common.OptionMapRWMutex.Unlock()
	})
	model.CaptureTenantOptionDefaults()
	// The operator customizes the default tenant's header nav; the dual write
	// also refreshes the platform option map, like a legacy save does.
	require.NoError(t, model.UpdateDefaultTenantOption("HeaderNavModules", `{"home":false,"pricing":{"enabled":false}}`))
	require.NoError(t, model.UpdateDefaultTenantOption("SidebarModulesAdmin", `{"console":{"enabled":false}}`))

	router := gin.New()
	router.GET("/api/status", GetStatus)
	custom := `{"home":false,"pricing":{"enabled":false}}`
	for _, url := range []string{"/api/status", "/api/status?tenant=default"} {
		data := fetchStatusData(t, router, url)
		assert.JSONEq(t, custom, data["HeaderNavModules"].(string), url)
		assert.JSONEq(t, `{"console":{"enabled":false}}`, data["SidebarModulesAdmin"].(string), url)
	}

	// Tenant B never configured module visibility and serves the program
	// built-in defaults, not the default tenant's customization.
	data := fetchStatusData(t, router, "/api/status?tenant=b")
	assert.Equal(t, "", data["HeaderNavModules"])
	assert.Equal(t, "", data["SidebarModulesAdmin"])

	// Once B saves its own values, B reads its own.
	require.NoError(t, model.UpdateTenantOption(b.ID, "HeaderNavModules", `{"home":true,"pricing":{"enabled":false}}`))
	data = fetchStatusData(t, router, "/api/status?tenant=b")
	assert.JSONEq(t, `{"home":true,"pricing":{"enabled":false}}`, data["HeaderNavModules"].(string))
}

// A saved tenant setting is read back by its consumer in that tenant and not
// by another tenant: the public status and notice endpoints resolve the
// requested tenant's stored values.
func TestStatusServesTenantContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
	require.NoError(t, db.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	a := model.Tenant{Slug: "a", Name: "A", Status: common.UserStatusEnabled}
	b := model.Tenant{Slug: "b", Name: "B", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&a).Error)
	require.NoError(t, db.Create(&b).Error)
	require.NoError(t, model.UpdateTenantOption(a.ID, "HeaderNavModules", `{"home":false}`))
	require.NoError(t, model.UpdateTenantOption(a.ID, "console_setting.announcements", `[{"content":"A only","publishDate":"2026-07-20T00:00:00Z","type":"warning"}]`))
	require.NoError(t, model.UpdateTenantOption(a.ID, "console_setting.announcements_enabled", "true"))
	require.NoError(t, model.UpdateTenantOption(a.ID, "Chats", `[{"name":"A Chat","url":"https://a.example.com"}]`))
	require.NoError(t, model.UpdateTenantOption(a.ID, "Notice", "notice of A"))
	require.NoError(t, model.UpdateTenantOption(b.ID, "console_setting.announcements", `[{"content":"B only","publishDate":"2026-07-20T00:00:00Z","type":"success"}]`))
	require.NoError(t, model.UpdateTenantOption(b.ID, "console_setting.announcements_enabled", "true"))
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
	router.GET("/api/notice", GetNotice)
	data := fetchStatusData(t, router, "/api/status?tenant=a")
	assert.JSONEq(t, `{"home":false}`, data["HeaderNavModules"].(string))
	announcements := data["announcements"].([]any)
	require.Len(t, announcements, 1)
	assert.Equal(t, "A only", announcements[0].(map[string]any)["content"])
	chats := data["chats"].([]any)
	require.Len(t, chats, 1)
	assert.Equal(t, "A Chat", chats[0].(map[string]any)["name"])

	// Tenant B serves its own announcement and none of tenant A's content.
	data = fetchStatusData(t, router, "/api/status?tenant=b")
	announcements = data["announcements"].([]any)
	require.Len(t, announcements, 1)
	assert.Equal(t, "B only", announcements[0].(map[string]any)["content"])
	assert.JSONEq(t, `{"home":true}`, data["HeaderNavModules"].(string))
	assert.Equal(t, "", fetchNoticeData(t, router, "/api/notice?tenant=b"))

	// The default tenant keeps the shared program values.
	defaultData := fetchStatusData(t, router, "/api/status")
	assert.JSONEq(t, `{"home":true}`, defaultData["HeaderNavModules"].(string))
	assert.Empty(t, defaultData["announcements"])
	// A tenant without stored chat presets falls back to the shared program
	// list, so B serves the same presets as the default tenant.
	assert.Equal(t, defaultData["chats"], data["chats"])
	assert.Equal(t, "notice of A", fetchNoticeData(t, router, "/api/notice?tenant=a"))
	assert.Equal(t, "", fetchNoticeData(t, router, "/api/notice"))
}
