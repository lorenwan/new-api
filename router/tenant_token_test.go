package router

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTenantTokenRouterTest(t *testing.T, databaseDSN ...string) (*gin.Engine, []model.Tenant, *model.User, *model.User) {
	t.Helper()
	setupRelayRouterTestDB(t, databaseDSN...)
	require.NoError(t, model.DB.AutoMigrate(
		&model.Channel{},
		&model.Model{},
		&model.Vendor{},
		&model.PrefillGroup{},
		&model.SystemTask{},
		&model.SystemTaskLock{},
		&model.UserSession{},
		&model.UserAccessToken{},
		&model.AuditLog{},
		&model.Log{},
		&model.Tenant{},
		&model.TenantMembership{},
		&model.TenantUserAccount{},
		&model.AuthFlow{},
		&model.TwoFA{},
		&model.TwoFABackupCode{},
		&model.PasskeyCredential{},
		&model.CasbinRule{},
		&model.AuthzRole{},
		&model.Option{},
		&model.TenantOption{},
	))
	require.NoError(t, i18n.Init())
	require.NoError(t, authz.Init(model.DB))
	model.InitChannelCache()

	tenants := []model.Tenant{
		{Slug: "default", Name: "Default", Status: common.UserStatusEnabled},
		{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled},
		{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled},
		{Slug: "disabled", Name: "Disabled", Status: common.UserStatusDisabled},
	}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
	}

	multiMember := &model.User{
		Username: "multi-member", AffCode: "mm1", Role: common.RoleCommonUser,
		Status: common.UserStatusEnabled, Group: "default", Quota: 555, UsedQuota: 55, AuthVersion: 1,
	}
	platformRoot := &model.User{
		Username: "plat-root", AffCode: "pr1", Role: common.RoleRootUser,
		Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1,
	}
	for _, u := range []*model.User{multiMember, platformRoot} {
		require.NoError(t, model.DB.Create(u).Error)
	}

	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[0].ID, UserID: multiMember.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: multiMember.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: multiMember.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[1].ID, UserID: multiMember.Id, Quota: 111, UsedQuota: 11}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[2].ID, UserID: multiMember.Id, Quota: 222, UsedQuota: 22}).Error)

	alphaCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-ch", Type: 1, Key: "sk-alpha", Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	betaCh := &model.Channel{TenantID: tenants[2].ID, Name: "beta-ch", Type: 1, Key: "sk-beta", Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, alphaCh.Insert())
	require.NoError(t, betaCh.Insert())
	model.InitChannelCache()

	engine := gin.New()
	SetApiRouter(engine)
	SetRelayRouter(engine)
	return engine, tenants, multiMember, platformRoot
}

func issueSessionPasswordProof(t *testing.T, engine *gin.Engine, authBearer string, user *model.User, scope string, contextJSON string) string {
	t.Helper()
	if user.Password == "" {
		hash, err := common.Password2Hash("secret-pass")
		require.NoError(t, err)
		require.NoError(t, model.DB.Model(user).Update("password", hash).Error)
		user.Password = hash
	}
	body := fmt.Sprintf(`{"method":"password","scope":%q,"context":%s,"password":"secret-pass"}`, scope, contextJSON)
	rec := doJSONRequest(t, engine, http.MethodPost, "/api/verify", authBearer, body)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			ProofToken string `json:"proof_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp))
	require.True(t, resp.Success, resp.Message)
	return resp.Data.ProofToken
}

func TestTenantAPIKeyCRUDIsolationAndBatchRejection(t *testing.T) {
	engine, tenants, member, _ := setupTenantTokenRouterTest(t)
	auth := authBearerForUser(t, member.Id)

	createIn := func(slug, name string) {
		rec := doJSONRequest(t, engine, http.MethodPost, "/api/token/?tenant="+slug, auth, fmt.Sprintf(`{"name":%q,"remain_quota":500,"expired_time":-1,"unlimited_quota":false}`, name))
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"success":true`, rec.Body.String())
	}
	createIn("alpha", "alpha-key")
	createIn("beta", "beta-key")

	listTokens := func(slug string) []model.Token {
		rec := doJSONRequest(t, engine, http.MethodGet, "/api/token/?tenant="+slug, auth, "")
		require.Equal(t, http.StatusOK, rec.Code)
		var resp struct {
			Success bool `json:"success"`
			Data    struct {
				Items []model.Token `json:"items"`
				Total int           `json:"total"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp))
		require.True(t, resp.Success)
		return resp.Data.Items
	}
	alphaItems := listTokens("alpha")
	betaItems := listTokens("beta")
	require.Len(t, alphaItems, 1)
	require.Len(t, betaItems, 1)
	assert.Equal(t, "alpha-key", alphaItems[0].Name)
	assert.Equal(t, tenants[1].ID, alphaItems[0].TenantID)
	assert.Equal(t, "beta-key", betaItems[0].Name)
	assert.Equal(t, tenants[2].ID, betaItems[0].TenantID)

	searchAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/token/search?tenant=alpha&keyword=beta", auth, "")
	assert.Contains(t, searchAlpha.Body.String(), `"total":0`)

	getAlpha := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/token/%d?tenant=alpha", alphaItems[0].Id), auth, "")
	assert.Contains(t, getAlpha.Body.String(), `"alpha-key"`)
	keyAlpha := doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/token/%d/key?tenant=alpha", alphaItems[0].Id), auth, "")
	assert.Contains(t, keyAlpha.Body.String(), `"success":true`)

	crossCalls := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{"get", http.MethodGet, fmt.Sprintf("/api/token/%d?tenant=beta", alphaItems[0].Id), ""},
		{"copy key", http.MethodPost, fmt.Sprintf("/api/token/%d/key?tenant=beta", alphaItems[0].Id), ""},
		{"update", http.MethodPut, "/api/token/?tenant=beta", fmt.Sprintf(`{"id":%d,"name":"hijack","remain_quota":100,"expired_time":-1}`, alphaItems[0].Id)},
		{"delete", http.MethodDelete, fmt.Sprintf("/api/token/%d?tenant=beta", alphaItems[0].Id), ""},
		{"mixed batch keys", http.MethodPost, "/api/token/batch/keys?tenant=beta", fmt.Sprintf(`{"ids":[%d,%d]}`, betaItems[0].Id, alphaItems[0].Id)},
		{"mixed batch delete", http.MethodPost, "/api/token/batch?tenant=beta", fmt.Sprintf(`{"ids":[%d,%d]}`, betaItems[0].Id, alphaItems[0].Id)},
	}
	for _, tc := range crossCalls {
		rec := doJSONRequest(t, engine, tc.method, tc.path, auth, tc.body)
		var resp struct {
			Success bool `json:"success"`
		}
		if rec.Code == http.StatusOK {
			require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp), tc.name)
			assert.False(t, resp.Success, "%s unexpectedly succeeded: %s", tc.name, rec.Body.String())
		} else {
			assert.GreaterOrEqual(t, rec.Code, 400, tc.name)
		}
	}

	assert.Len(t, listTokens("alpha"), 1)
	assert.Len(t, listTokens("beta"), 1)

	updAlpha := doJSONRequest(t, engine, http.MethodPut, "/api/token/?tenant=alpha", auth, fmt.Sprintf(`{"id":%d,"name":"alpha-renamed","remain_quota":600,"expired_time":-1}`, alphaItems[0].Id))
	assert.Contains(t, updAlpha.Body.String(), `"alpha-renamed"`)
	batchKeysBeta := doJSONRequest(t, engine, http.MethodPost, "/api/token/batch/keys?tenant=beta", auth, fmt.Sprintf(`{"ids":[%d]}`, betaItems[0].Id))
	assert.Contains(t, batchKeysBeta.Body.String(), fmt.Sprintf(`"%d"`, betaItems[0].Id))
	var tokAudit model.AuditLog
	require.NoError(t, model.DB.Where("action = ?", "token.key_view_batch").Order("id desc").First(&tokAudit).Error)
	encodedParams, err := common.Marshal(tokAudit.Other.Op.Params)
	require.NoError(t, err)
	assert.Contains(t, string(encodedParams), `"target_tenant_slug":"beta"`)

	autoGroups := doJSONRequest(t, engine, http.MethodGet, "/api/token/auto-groups?tenant=alpha", auth, "")
	assert.Equal(t, http.StatusOK, autoGroups.Code)
	assert.Contains(t, autoGroups.Body.String(), `"success":true`)
}

func TestTenantAPIKeyRemovalVsDisableLifecycle(t *testing.T) {
	engine, tenants, member, platRoot := setupTenantTokenRouterTest(t)

	alphaKey := &model.Token{
		UserId: member.Id, Key: "alphalife0123456789abcdef0123456789abcdef012",
		Status: common.TokenStatusEnabled, Name: "alpha-life", UnlimitedQuota: true, ExpiredTime: -1,
	}
	betaKey := &model.Token{
		UserId: member.Id, Key: "betalife0123456789abcdef0123456789abcdef0123",
		Status: common.TokenStatusEnabled, Name: "beta-life", UnlimitedQuota: true, ExpiredTime: -1,
	}
	require.NoError(t, alphaKey.InsertForTenant(tenants[1].ID))
	require.NoError(t, betaKey.InsertForTenant(tenants[2].ID))

	callModelList := func(rawKey string) int {
		return doJSONRequest(t, engine, http.MethodGet, "/v1/models", "Bearer sk-"+rawKey, "").Code
	}
	callUsage := func(rawKey string) int {
		return doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+rawKey, "").Code
	}

	assert.Equal(t, http.StatusOK, callModelList(alphaKey.Key))
	assert.Equal(t, http.StatusOK, callUsage(alphaKey.Key))
	assert.Equal(t, http.StatusOK, callModelList(betaKey.Key))
	asyncTask := doJSONRequest(t, engine, http.MethodPost, "/mj/submit/imagine", "Bearer sk-"+alphaKey.Key, `{"prompt":"hello"}`)
	assert.NotEqual(t, http.StatusForbidden, asyncTask.Code)
	assert.NotContains(t, asyncTask.Body.String(), "TENANT_SCOPE_UNAVAILABLE")
	completion := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+alphaKey.Key, `{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`)
	assert.NotContains(t, completion.Body.String(), "TENANT_SCOPE_UNAVAILABLE")

	// Disabling membership in Alpha temporarily blocks Alpha's key; Beta keeps working.
	require.NoError(t, model.DB.Model(&model.TenantMembership{}).
		Where("tenant_id = ? AND user_id = ?", tenants[1].ID, member.Id).
		Update("status", common.UserStatusDisabled).Error)
	assert.Equal(t, http.StatusForbidden, callModelList(alphaKey.Key))
	assert.Equal(t, http.StatusForbidden, callUsage(alphaKey.Key))
	assert.Equal(t, http.StatusOK, callModelList(betaKey.Key))

	// Re-enabling membership restores Alpha's original key status and expiry.
	require.NoError(t, model.DB.Model(&model.TenantMembership{}).
		Where("tenant_id = ? AND user_id = ?", tenants[1].ID, member.Id).
		Update("status", common.UserStatusEnabled).Error)
	assert.Equal(t, http.StatusOK, callModelList(alphaKey.Key))
	assert.Equal(t, http.StatusOK, callUsage(alphaKey.Key))

	// Removing member from Alpha permanently revokes Alpha's old keys; re-adding does NOT revive old keys.
	rootAuth := authBearerForUser(t, platRoot.Id)
	removeProof := issueSessionPasswordProof(t, engine, rootAuth, platRoot, service.VerificationScopeAdminUserDelete,
		fmt.Sprintf(`{"user_id":%d,"tenant_id":%d}`, member.Id, tenants[1].ID))
	removeRec := doJSONRequest(t, engine, http.MethodDelete, fmt.Sprintf("/api/tenants/%d/users/%d", tenants[1].ID, member.Id), rootAuth, "",
		[2]string{"X-Security-Proof", removeProof})
	require.Equal(t, http.StatusOK, removeRec.Code, removeRec.Body.String())

	assert.Equal(t, http.StatusUnauthorized, callModelList(alphaKey.Key))
	assert.Equal(t, http.StatusUnauthorized, callUsage(alphaKey.Key))
	assert.Equal(t, http.StatusOK, callModelList(betaKey.Key))

	rejoinRec := doJSONRequest(t, engine, http.MethodPut, fmt.Sprintf("/api/tenants/%d/users/%d", tenants[1].ID, member.Id), rootAuth, `{"role":1,"group":"default","status":1}`)
	require.Equal(t, http.StatusOK, rejoinRec.Code, rejoinRec.Body.String())
	assert.Equal(t, http.StatusUnauthorized, callModelList(alphaKey.Key))
	assert.Equal(t, http.StatusUnauthorized, callUsage(alphaKey.Key))

	newAlphaKey := &model.Token{
		UserId: member.Id, Key: "alphanew0123456789abcdef0123456789abcdef0123",
		Status: common.TokenStatusEnabled, Name: "alpha-new", UnlimitedQuota: true, ExpiredTime: -1,
	}
	require.NoError(t, newAlphaKey.InsertForTenant(tenants[1].ID))
	assert.Equal(t, http.StatusOK, callModelList(newAlphaKey.Key))

	rootCreate := doJSONRequest(t, engine, http.MethodPost, "/api/token/?tenant=alpha", rootAuth, `{"name":"root-ops-key","unlimited_quota":true,"expired_time":-1}`)
	assert.Contains(t, rootCreate.Body.String(), `"success":true`)
}

func TestTenantAPIKeyReadOnlyStatusAndQuotaIsolation(t *testing.T) {
	engine, tenants, member, _ := setupTenantTokenRouterTest(t)

	expiredAlpha := &model.Token{
		UserId: member.Id, Key: "expalpha0123456789abcdef0123456789abcdef012",
		Status: common.TokenStatusEnabled, Name: "exp-alpha", UnlimitedQuota: true,
		ExpiredTime: time.Now().Add(-time.Hour).Unix(), AllowUserQuotaQuery: true, RemainQuota: 10,
	}
	disabledAlpha := &model.Token{
		UserId: member.Id, Key: "disalpha0123456789abcdef0123456789abcdef012",
		Status: common.TokenStatusDisabled, Name: "dis-alpha", UnlimitedQuota: true,
		ExpiredTime: -1, AllowUserQuotaQuery: true,
	}
	activeBeta := &model.Token{
		UserId: member.Id, Key: "actbeta0123456789abcdef0123456789abcdef0123",
		Status: common.TokenStatusEnabled, Name: "act-beta", UnlimitedQuota: false,
		ExpiredTime: -1, AllowUserQuotaQuery: true, RemainQuota: 50,
	}
	require.NoError(t, expiredAlpha.InsertForTenant(tenants[1].ID))
	require.NoError(t, disabledAlpha.InsertForTenant(tenants[1].ID))
	require.NoError(t, activeBeta.InsertForTenant(tenants[2].ID))

	assert.Equal(t, http.StatusUnauthorized, doJSONRequest(t, engine, http.MethodGet, "/v1/models", "Bearer sk-"+expiredAlpha.Key, "").Code)

	usageAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+expiredAlpha.Key, "")
	require.Equal(t, http.StatusOK, usageAlpha.Code)
	assert.Contains(t, usageAlpha.Body.String(), `"total_available":111`)
	assert.Contains(t, usageAlpha.Body.String(), `"total_used":11`)

	logAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/log/token", "Bearer sk-"+expiredAlpha.Key, "")
	assert.Equal(t, http.StatusOK, logAlpha.Code)

	usageBeta := doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+activeBeta.Key, "")
	require.Equal(t, http.StatusOK, usageBeta.Code)
	assert.Contains(t, usageBeta.Body.String(), `"total_available":222`)
	assert.Contains(t, usageBeta.Body.String(), `"total_used":22`)

	assert.Equal(t, http.StatusUnauthorized, doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+disabledAlpha.Key, "").Code)

	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/?tenant=beta", "Bearer sk-"+expiredAlpha.Key, "").Code)
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/log/token?tenant=beta", "Bearer sk-"+expiredAlpha.Key, "").Code)
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/?tenant=", "Bearer sk-"+expiredAlpha.Key, "").Code)

	legacyKey := &model.Token{UserId: member.Id, Key: "legacydefaultkey", Status: common.TokenStatusEnabled, UnlimitedQuota: true, ExpiredTime: -1}
	require.NoError(t, model.DB.Create(legacyKey).Error)
	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/v1/models", "Bearer sk-"+legacyKey.Key, "").Code)
	require.NoError(t, model.DB.Delete(&tenants[0]).Error)
	assert.Equal(t, http.StatusUnauthorized, doJSONRequest(t, engine, http.MethodGet, "/v1/models", "Bearer sk-"+legacyKey.Key, "").Code)

	require.NoError(t, model.DB.Model(&model.Tenant{}).Where("id = ?", tenants[1].ID).Update("status", common.UserStatusDisabled).Error)
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+expiredAlpha.Key, "").Code)
	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/usage/token/", "Bearer sk-"+activeBeta.Key, "").Code)
}

func TestTenantPATIssuanceScopeIsolationAndTabSafety(t *testing.T) {
	engine, tenants, member, _ := setupTenantTokenRouterTest(t)
	auth := authBearerForUser(t, member.Id)

	alphaCatRec := doJSONRequest(t, engine, http.MethodGet, "/api/user/access_tokens/catalog?tenant=alpha", auth, "")
	require.Equal(t, http.StatusOK, alphaCatRec.Code)
	assert.Contains(t, alphaCatRec.Body.String(), `"channel"`)
	assert.NotContains(t, alphaCatRec.Body.String(), `"resource":"option"`)
	assert.NotContains(t, alphaCatRec.Body.String(), `"resource":"plugin"`)

	betaCatRec := doJSONRequest(t, engine, http.MethodGet, "/api/user/access_tokens/catalog?tenant=beta", auth, "")
	require.Equal(t, http.StatusOK, betaCatRec.Code)
	assert.Contains(t, betaCatRec.Body.String(), `"api_key"`)
	assert.NotContains(t, betaCatRec.Body.String(), `"channel"`)

	betaProof := issueSessionPasswordProof(t, engine, auth, member, service.VerificationScopeAccessTokenGenerate,
		fmt.Sprintf(`{"scopes":["api_key:read"],"expires_at":0,"tenant_id":%d}`, tenants[2].ID))
	mismatchCreate := doJSONRequest(t, engine, http.MethodPost, "/api/user/access_tokens?tenant=alpha", auth,
		`{"name":"cross-proof","scopes":["api_key:read"],"expires_at":0}`, [2]string{"X-Security-Proof", betaProof})
	assert.Equal(t, http.StatusForbidden, mismatchCreate.Code)

	alphaProof := issueSessionPasswordProof(t, engine, auth, member, service.VerificationScopeAccessTokenGenerate,
		fmt.Sprintf(`{"scopes":["api_key:read","api_key:write","channel:read","channel:secret_view","profile:read"],"expires_at":0,"tenant_id":%d}`, tenants[1].ID))
	createAlphaPAT := doJSONRequest(t, engine, http.MethodPost, "/api/user/access_tokens?tenant=alpha", auth,
		`{"name":"alpha-pat","scopes":["api_key:read","api_key:write","channel:read","channel:secret_view","profile:read"],"expires_at":0}`,
		[2]string{"X-Security-Proof", alphaProof})
	require.Equal(t, http.StatusOK, createAlphaPAT.Code, createAlphaPAT.Body.String())
	var createResp struct {
		Success bool `json:"success"`
		Data    struct {
			Token string `json:"token"`
			Item  struct {
				ID         int    `json:"id"`
				TenantID   int    `json:"tenant_id"`
				TenantSlug string `json:"tenant_slug"`
				TenantName string `json:"tenant_name"`
			} `json:"item"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(createAlphaPAT.Body.Bytes(), &createResp))
	require.True(t, createResp.Success)
	assert.Equal(t, tenants[1].ID, createResp.Data.Item.TenantID)
	assert.Equal(t, "alpha", createResp.Data.Item.TenantSlug)
	assert.Equal(t, "Alpha", createResp.Data.Item.TenantName)
	patA := createResp.Data.Token
	patAID := createResp.Data.Item.ID

	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/channel/?tenant=alpha", "Bearer "+patA, "").Code)
	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/token/?tenant=alpha", "Bearer "+patA, "").Code)

	var alphaCh model.Channel
	require.NoError(t, model.DB.Where("tenant_id = ?", tenants[1].ID).First(&alphaCh).Error)
	var betaCh model.Channel
	require.NoError(t, model.DB.Where("tenant_id = ?", tenants[2].ID).First(&betaCh).Error)

	require.NoError(t, model.DB.Create(&model.TwoFA{UserId: member.Id, IsEnabled: true, Secret: "JBSWY3DPEHPK3PXP"}).Error)
	backupHash1, err := common.HashBackupCode("ABCD-1234")
	require.NoError(t, err)
	backupHash2, err := common.HashBackupCode("EFGH-5678")
	require.NoError(t, err)
	require.NoError(t, model.DB.Create(&model.TwoFABackupCode{UserId: member.Id, CodeHash: backupHash1}).Error)
	require.NoError(t, model.DB.Create(&model.TwoFABackupCode{UserId: member.Id, CodeHash: backupHash2}).Error)

	alphaKeyVerify := doJSONRequest(t, engine, http.MethodPost, "/api/verify", "Bearer "+patA,
		fmt.Sprintf(`{"method":"2fa","scope":"channel.key.read","context":{"channel_id":%d,"tenant_id":%d},"code":"ABCD-1234"}`, alphaCh.Id, tenants[1].ID))
	require.Equal(t, http.StatusOK, alphaKeyVerify.Code)
	var keyVerifyResp struct {
		Success bool `json:"success"`
		Data    struct {
			ProofToken string `json:"proof_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(alphaKeyVerify.Body.Bytes(), &keyVerifyResp))
	require.True(t, keyVerifyResp.Success, alphaKeyVerify.Body.String())
	revealAlpha := doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/%d/key?tenant=alpha", alphaCh.Id), "Bearer "+patA, "", [2]string{"X-Security-Proof", keyVerifyResp.Data.ProofToken})
	assert.Equal(t, http.StatusOK, revealAlpha.Code)
	assert.Contains(t, revealAlpha.Body.String(), "sk-alpha")

	betaKeyVerify := doJSONRequest(t, engine, http.MethodPost, "/api/verify", "Bearer "+patA,
		fmt.Sprintf(`{"method":"2fa","scope":"channel.key.read","context":{"channel_id":%d,"tenant_id":%d},"code":"EFGH-5678"}`, betaCh.Id, tenants[2].ID))
	assert.Contains(t, betaKeyVerify.Body.String(), `"success":false`)
	assert.Contains(t, betaKeyVerify.Body.String(), "SECURITY_ACTION_FORBIDDEN")

	for _, path := range []string{
		"/api/token/?tenant=beta",
		"/api/token/?tenant=default",
		"/api/token/",
	} {
		rec := doJSONRequest(t, engine, http.MethodGet, path, "Bearer "+patA, "")
		assert.Equal(t, http.StatusForbidden, rec.Code, path)
		assert.Contains(t, rec.Body.String(), "ACCESS_TOKEN_TENANT_MISMATCH", path)
	}
	var mismatchAudit model.AuditLog
	require.NoError(t, model.DB.Where("category = ? AND success = ?", model.AuditCategoryAccessToken, false).Order("id desc").First(&mismatchAudit).Error)
	require.NotNil(t, mismatchAudit.Other.Op)
	auditParams, _ := common.Marshal(mismatchAudit.Other.Op.Params)
	assert.Contains(t, string(auditParams), `"failure_reason":"tenant_mismatch"`)

	// Non-root user is blocked on scope=platform by TENANT_ACCESS_DENIED, and even a platform root's
	// non-default PAT is blocked from crossing into scope=platform by ACCESS_TOKEN_TENANT_MISMATCH.
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/user/self?scope=platform", "Bearer "+patA, "").Code)
	platPATRaw := model.AccessTokenPrefix + "rootpat0123456789abcdefghijklmnopqrstuvwxyz"
	platPAT := &model.UserAccessToken{
		UserId: member.Id, TenantID: tenants[1].ID, Name: "alpha-plat-pat",
		TokenHash: model.AccessTokenFingerprint(platPATRaw), TokenHint: model.AccessTokenHint(platPATRaw),
	}
	require.NoError(t, platPAT.SetScopes([]string{"profile:read"}))
	require.NoError(t, model.DB.Create(&model.User{Id: 0, Username: "p2-root", AffCode: "p2", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1}).Error)
	var p2Root model.User
	require.NoError(t, model.DB.Where("username = ?", "p2-root").First(&p2Root).Error)
	platPAT.UserId = p2Root.Id
	require.NoError(t, model.DB.Create(platPAT).Error)
	recPlatMismatch := doJSONRequest(t, engine, http.MethodGet, "/api/user/self?scope=platform", "Bearer "+platPATRaw, "")
	assert.Equal(t, http.StatusForbidden, recPlatMismatch.Code)
	assert.Contains(t, recPlatMismatch.Body.String(), "ACCESS_TOKEN_TENANT_MISMATCH")

	suffix, err := common.GenerateRandomCharsKey(43)
	require.NoError(t, err)
	legacyPATRaw := model.AccessTokenPrefix + suffix
	legacyPAT := &model.UserAccessToken{
		Name: "legacy-pat", TokenHash: model.AccessTokenFingerprint(legacyPATRaw), TokenHint: model.AccessTokenHint(legacyPATRaw),
	}
	require.NoError(t, legacyPAT.SetScopes([]string{"api_key:read", "profile:read"}))
	require.NoError(t, model.CreateUserAccessToken(member.Id, legacyPAT, service.AccessTokenMaxPerUser))
	assert.Equal(t, 0, legacyPAT.TenantID)

	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/token/", "Bearer "+legacyPATRaw, "").Code)
	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/token/?tenant=default", "Bearer "+legacyPATRaw, "").Code)
	rejectAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/token/?tenant=alpha", "Bearer "+legacyPATRaw, "")
	assert.Equal(t, http.StatusForbidden, rejectAlpha.Code)
	assert.Contains(t, rejectAlpha.Body.String(), "ACCESS_TOKEN_TENANT_MISMATCH")

	require.NoError(t, model.DB.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ?", tenants[2].ID, member.Id).Update("role", common.RoleRootUser).Error)
	require.NoError(t, model.DB.Model(&model.TenantMembership{}).Where("tenant_id = ? AND user_id = ?", tenants[1].ID, member.Id).Update("role", common.RoleCommonUser).Error)

	renameRec := doJSONRequest(t, engine, http.MethodPatch, fmt.Sprintf("/api/user/access_tokens/%d?tenant=beta", patAID), auth, `{"name":"alpha-pat-renamed"}`)
	require.Equal(t, http.StatusOK, renameRec.Code)
	reloadedPATA, err := model.GetUserAccessToken(member.Id, patAID)
	require.NoError(t, err)
	assert.Equal(t, tenants[1].ID, reloadedPATA.TenantID)

	backupHash3, err := common.HashBackupCode("IJKL-9012")
	require.NoError(t, err)
	require.NoError(t, model.DB.Create(&model.TwoFABackupCode{UserId: member.Id, CodeHash: backupHash3}).Error)
	proofBody := fmt.Sprintf(`{"method":"2fa","scope":%q,"context":%s,"code":"IJKL-9012"}`,
		service.VerificationScopeAccessTokenUpdate, fmt.Sprintf(`{"token_id":%d,"scopes":["channel:read"]}`, patAID))
	updateVerifyRec := doJSONRequest(t, engine, http.MethodPost, "/api/verify", auth, proofBody)
	require.Equal(t, http.StatusOK, updateVerifyRec.Code)
	var updateProofResp struct {
		Success bool `json:"success"`
		Data    struct {
			ProofToken string `json:"proof_token"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(updateVerifyRec.Body.Bytes(), &updateProofResp))
	require.True(t, updateProofResp.Success, updateVerifyRec.Body.String())
	updateProof := updateProofResp.Data.ProofToken
	escalateRec := doJSONRequest(t, engine, http.MethodPatch, fmt.Sprintf("/api/user/access_tokens/%d?tenant=beta", patAID), auth,
		`{"name":"alpha-pat-renamed","scopes":["channel:read"]}`, [2]string{"X-Security-Proof", updateProof})
	assert.Equal(t, http.StatusBadRequest, escalateRec.Code)
	assert.Contains(t, escalateRec.Body.String(), "ACCESS_TOKEN_SCOPE_FORBIDDEN")

	listPAT := doJSONRequest(t, engine, http.MethodGet, "/api/user/access_tokens", auth, "")
	assert.Equal(t, http.StatusOK, listPAT.Code)
	assert.True(t, strings.Contains(listPAT.Body.String(), `"tenant_slug":"alpha"`) && strings.Contains(listPAT.Body.String(), `"tenant_slug":"default"`))
}

func TestTenantRewardRoutesAndFirstWalletBonus(t *testing.T) {
	engine, tenants, member, platformRoot := setupTenantTokenRouterTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Checkin{}, &model.Redemption{}))

	beforeBonus, beforeTurnstile := common.QuotaForNewUser, common.TurnstileCheckEnabled
	payment := operation_setting.GetPaymentSetting()
	beforeConfirmed, beforeVersion := payment.ComplianceConfirmed, payment.ComplianceTermsVersion
	common.QuotaForNewUser, common.TurnstileCheckEnabled = 37, false
	payment.ComplianceConfirmed, payment.ComplianceTermsVersion = true, operation_setting.CurrentComplianceTermsVersion
	t.Cleanup(func() {
		common.QuotaForNewUser, common.TurnstileCheckEnabled = beforeBonus, beforeTurnstile
		payment.ComplianceConfirmed, payment.ComplianceTermsVersion = beforeConfirmed, beforeVersion
	})

	auth := authBearerForUser(t, member.Id)
	for key, value := range map[string]string{
		"checkin_setting.enabled":   "true",
		"checkin_setting.min_quota": "50",
		"checkin_setting.max_quota": "50",
	} {
		require.NoError(t, model.UpdateTenantOption(tenants[1].ID, key, value))
	}
	statusA := doJSONRequest(t, engine, http.MethodGet, "/api/status?tenant=alpha", "", "")
	statusB := doJSONRequest(t, engine, http.MethodGet, "/api/status?tenant=beta", "", "")
	assert.Contains(t, statusA.Body.String(), `"checkin_enabled":true`)
	assert.Contains(t, statusB.Body.String(), `"checkin_enabled":false`)
	checkin := doJSONRequest(t, engine, http.MethodPost, "/api/user/checkin?tenant=alpha", auth, "")
	assert.Contains(t, checkin.Body.String(), `"quota_awarded":50`)
	otherCheckin := doJSONRequest(t, engine, http.MethodPost, "/api/user/checkin?tenant=beta", auth, "")
	assert.Contains(t, otherCheckin.Body.String(), `"success":false`)

	info := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup/info?tenant=beta", auth, "")
	require.Equal(t, http.StatusOK, info.Code)
	assert.Contains(t, info.Body.String(), `"enable_redemption":true`)
	assert.Contains(t, info.Body.String(), `"pay_methods":[]`)

	create := doJSONRequest(t, engine, http.MethodPost, "/api/user/?tenant=alpha", auth, `{"username":"reward-child","password":"RewardChild-Setup123!","role":1}`)
	require.Contains(t, create.Body.String(), `"success":true`)
	var child model.User
	require.NoError(t, model.DB.Where("username = ?", "reward-child").First(&child).Error)
	childA, err := model.GetTenantUserAccount(tenants[1].ID, child.Id)
	require.NoError(t, err)
	assert.Equal(t, 37, childA.Quota)
	rootAuth := authBearerForUser(t, platformRoot.Id)
	assign := doJSONRequest(t, engine, http.MethodPut, fmt.Sprintf("/api/tenants/%d/users/%d", tenants[2].ID, child.Id), rootAuth, `{"role":1,"group":"default","status":1}`)
	require.Contains(t, assign.Body.String(), `"success":true`)
	childB, err := model.GetTenantUserAccount(tenants[2].ID, child.Id)
	require.NoError(t, err)
	assert.Zero(t, childB.Quota)

	aff := doJSONRequest(t, engine, http.MethodPost, "/api/user/aff_transfer?tenant=beta", auth, `{"quota":1}`)
	assert.Equal(t, http.StatusForbidden, aff.Code)
}
