package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlatformRootCanCreateTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "tenant-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodPost, "/api/tenants", strings.NewReader(`{"slug":"acme","name":"Acme"}`))
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"slug":"acme"`)
}

func TestTenantListRequiresPlatformRoot(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	engine := gin.New()
	SetApiRouter(engine)
	for _, tc := range []struct {
		name string
		role int
		want int
	}{
		{"root", common.RoleRootUser, http.StatusOK},
		{"user", common.RoleCommonUser, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := model.User{Username: tc.name, AffCode: tc.name, Role: tc.role, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
			require.NoError(t, model.DB.Create(&user).Error)
			bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/api/tenants", nil)
			req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, req)
			assert.Equal(t, tc.want, recorder.Code)
			if tc.role == common.RoleRootUser {
				assert.Contains(t, recorder.Body.String(), `"slug":"default"`)
			}
		})
	}
}

func TestPlatformRootCanDisableTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "tenant-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	tenant := model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(&tenant).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodPatch, "/api/tenants/1", strings.NewReader(`{"name":"Acme Inc","status":2}`))
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"name":"Acme Inc"`)
	assert.Contains(t, recorder.Body.String(), `"status":2`)
}

func TestPlatformRootAssignsExistingUserToTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	root := model.User{Username: "root", AffCode: "root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	user := model.User{Username: "user", AffCode: "user", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&root).Error)
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	rootSession, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	userSession, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodPut, "/api/tenants/1/users/2", strings.NewReader(`{"role":100,"group":"default","status":1}`))
	req.Header.Set("Authorization", "Bearer "+rootSession.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	req = httptest.NewRequest(http.MethodGet, "/api/user/self/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+userSession.AccessToken)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"slug":"acme"`)
	assert.Contains(t, recorder.Body.String(), `"role":100`)
}

func TestNewUserBelongsToDefaultTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	user := model.User{Username: "new-user", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, user.Insert(0))
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"slug":"default"`)
}

func TestTenantScopeDoesNotGrantDefaultResources(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "member", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/aff?tenant=acme", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)

	adminReq := httptest.NewRequest(http.MethodGet, "/api/channel/?tenant=acme", nil)
	adminReq.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	adminRec := httptest.NewRecorder()
	engine.ServeHTTP(adminRec, adminReq)
	assert.Equal(t, http.StatusForbidden, adminRec.Code)
}

func TestDisabledDefaultMembershipRejectsExplicitTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "member", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusDisabled}).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self/groups?tenant=default", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestRevokedDefaultMembershipCannotUseLegacyRoute(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "member", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusDisabled}).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self/groups", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestTenantRootCannotUsePlatformRootEndpoint(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "tenant-root", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/option/", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestSelfUsesSelectedTenantMembership(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "member", Role: common.RoleAdminUser, Status: common.UserStatusEnabled, Group: "default", Quota: 900, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleCommonUser, Group: "acme", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: 1, UserID: user.Id, Quota: 25}).Error)
	bundle, err := service.CreateLoginSession(user.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self?tenant=acme", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"role":1`)
	assert.Contains(t, recorder.Body.String(), `"quota":25`)
}

func TestPlatformRootCanSelectUnassignedTenant(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	root := model.User{Username: "root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&root).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	bundle, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self/tenants", nil)
	req.Header.Set("Authorization", "Bearer "+bundle.AccessToken)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.Contains(t, recorder.Body.String(), `"slug":"acme"`)
}

func TestLegacyPATCannotReadNonDefaultTenantSelf(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}))
	user := model.User{Username: "member", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 1, UserID: user.Id, Role: common.RoleCommonUser, Group: "acme", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: 1, UserID: user.Id, Quota: 25}).Error)
	suffix, err := common.GenerateRandomCharsKey(43)
	require.NoError(t, err)
	raw := model.AccessTokenPrefix + suffix
	token := model.UserAccessToken{Name: "pat", TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
	require.NoError(t, token.SetScopes([]string{"profile:read"}))
	require.NoError(t, model.CreateUserAccessToken(user.Id, &token, service.AccessTokenMaxPerUser))
	engine := gin.New()
	SetApiRouter(engine)
	req := httptest.NewRequest(http.MethodGet, "/api/user/self?tenant=acme", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
}

func TestTenantRootManagesOwnTenantSettingsOnly(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}, &model.TenantOption{}, &model.Option{}, &model.SystemTask{}))
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}).Error)
	member := model.User{Username: "acme-root", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "acme01"}
	require.NoError(t, model.DB.Create(&member).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: 2, UserID: member.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	bundle, err := service.CreateLoginSession(member.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	engine := gin.New()
	SetApiRouter(engine)
	auth := "Bearer " + bundle.AccessToken

	put := func(url, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, url, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, req)
		return recorder
	}

	// The tenant Root manages the settings of the assigned tenant.
	recorder := put("/api/option/?tenant=acme", `{"key":"Notice","value":"Acme notice"}`)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), `"success":true`)
	req := httptest.NewRequest(http.MethodGet, "/api/option/?tenant=acme", nil)
	req.Header.Set("Authorization", auth)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), "Acme notice")

	// Other tenants and the platform scope stay out of reach.
	recorder = put("/api/option/?tenant=default", `{"key":"Notice","value":"wrong"}`)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
	recorder = put("/api/option/?tenant=acme&scope=platform", `{"key":"SystemName","value":"wrong"}`)
	assert.Equal(t, http.StatusForbidden, recorder.Code)
	recorder = put("/api/option/", `{"key":"SystemName","value":"wrong"}`)
	assert.Equal(t, http.StatusForbidden, recorder.Code)

	// The platform Root keeps managing platform settings.
	root := model.User{Username: "platform-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, AffCode: "root01"}
	require.NoError(t, model.DB.Create(&root).Error)
	rootBundle, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	req = httptest.NewRequest(http.MethodPut, "/api/option/", strings.NewReader(`{"key":"SystemName","value":"Platform"}`))
	req.Header.Set("Authorization", "Bearer "+rootBundle.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Contains(t, recorder.Body.String(), `"success":true`)
}

func TestGetTenantSummary(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.UserAccessToken{}, &model.AuditLog{}, &model.Tenant{}, &model.TenantMembership{}, &model.TenantUserAccount{}, &model.TenantOption{}, &model.Channel{}, &model.Token{}))

	root := model.User{Username: "platform-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 1000, UsedQuota: 200, AffCode: "root99"}
	member := model.User{Username: "member", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1, Quota: 500, UsedQuota: 50, AffCode: "mem99"}
	require.NoError(t, model.DB.Create(&root).Error)
	require.NoError(t, model.DB.Create(&member).Error)

	def := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	acme := model.Tenant{Slug: "acme", Name: "Acme", Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(&def).Error)
	require.NoError(t, model.DB.Create(&acme).Error)

	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: acme.ID, UserID: member.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: acme.ID, UserID: root.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusDisabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: acme.ID, UserID: member.Id, Quota: 500000, UsedQuota: 12000}).Error)
	require.NoError(t, model.DB.Create(&model.Channel{TenantID: acme.ID, Name: "acme-enabled", Type: 1, Key: "sk-1", Status: common.ChannelStatusEnabled, Models: "gpt-4o", Group: "default"}).Error)
	require.NoError(t, model.DB.Create(&model.Channel{TenantID: acme.ID, Name: "acme-disabled", Type: 1, Key: "sk-2", Status: common.ChannelStatusManuallyDisabled, Models: "gpt-4o", Group: "default"}).Error)
	require.NoError(t, model.DB.Create(&model.Token{TenantID: acme.ID, UserId: member.Id, Key: "acmeSum0123456789abcdef0123456789abcdef012345", Name: "k1", Status: common.TokenStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantOption{TenantID: acme.ID, Key: "Notice", Value: "Acme hello"}).Error)

	rootBundle, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)
	memberBundle, err := service.CreateLoginSession(member.Id, "password", "127.0.0.1", "tenant-test")
	require.NoError(t, err)

	engine := gin.New()
	SetApiRouter(engine)

	// Non-root user is denied.
	forbidReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tenants/%d/summary", acme.ID), nil)
	forbidReq.Header.Set("Authorization", "Bearer "+memberBundle.AccessToken)
	forbidRec := httptest.NewRecorder()
	engine.ServeHTTP(forbidRec, forbidReq)
	assert.Equal(t, http.StatusForbidden, forbidRec.Code)

	// Platform root reads tenant summary.
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/tenants/%d/summary", acme.ID), nil)
	req.Header.Set("Authorization", "Bearer "+rootBundle.AccessToken)
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var payload struct {
		Success bool `json:"success"`
		Data    struct {
			MemberCount         int64  `json:"member_count"`
			ActiveMemberCount   int64  `json:"active_member_count"`
			ChannelCount        int64  `json:"channel_count"`
			EnabledChannelCount int64  `json:"enabled_channel_count"`
			ActiveTokenCount    int64  `json:"active_token_count"`
			TotalQuota          int64  `json:"total_quota"`
			TotalUsedQuota      int64  `json:"total_used_quota"`
			Notice              string `json:"notice"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &payload))
	require.True(t, payload.Success)
	assert.EqualValues(t, 2, payload.Data.MemberCount)
	assert.EqualValues(t, 1, payload.Data.ActiveMemberCount)
	assert.EqualValues(t, 2, payload.Data.ChannelCount)
	assert.EqualValues(t, 1, payload.Data.EnabledChannelCount)
	assert.EqualValues(t, 1, payload.Data.ActiveTokenCount)
	assert.EqualValues(t, 500000, payload.Data.TotalQuota)
	assert.EqualValues(t, 12000, payload.Data.TotalUsedQuota)
	assert.Equal(t, "Acme hello", payload.Data.Notice)
}
