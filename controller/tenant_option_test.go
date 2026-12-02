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
	require.NoError(t, db.AutoMigrate(&model.Tenant{}, &model.TenantOption{}))
	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })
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
