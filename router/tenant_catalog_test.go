package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTenantCatalogRouterTest(t *testing.T) (*gin.Engine, []model.Tenant, *model.User, *model.User, *model.User) {
	t.Helper()
	setupRelayRouterTestDB(t)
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
		&model.QuotaData{},
		&model.Tenant{},
		&model.TenantMembership{},
		&model.TenantUserAccount{},
		&model.AuthFlow{},
		&model.TwoFA{},
		&model.PasskeyCredential{},
		&model.CasbinRule{},
		&model.AuthzRole{},
		&model.Option{},
		&model.TenantOption{},
	))
	require.NoError(t, i18n.Init())
	require.NoError(t, authz.Init(model.DB))

	tenants := []model.Tenant{
		{Slug: "default", Name: "Default", Status: common.UserStatusEnabled},
		{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled},
		{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled},
		{Slug: "disabled", Name: "Disabled", Status: common.UserStatusDisabled},
	}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
	}

	alphaUser := &model.User{Username: "alpha-root", AffCode: "a1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	betaUser := &model.User{Username: "beta-root", AffCode: "b1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	dualRoot := &model.User{Username: "dual-root", AffCode: "d1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	for _, u := range []*model.User{alphaUser, betaUser, dualRoot} {
		require.NoError(t, model.DB.Create(u).Error)
	}

	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: alphaUser.Id, Role: common.RoleRootUser, Group: "team-alpha", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: betaUser.Id, Role: common.RoleRootUser, Group: "team-beta", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: dualRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: dualRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)

	prevMemoryCache := common.MemoryCacheEnabled
	common.MemoryCacheEnabled = true
	t.Cleanup(func() {
		common.MemoryCacheEnabled = prevMemoryCache
	})

	engine := gin.New()
	SetApiRouter(engine)
	return engine, tenants, alphaUser, betaUser, dualRoot
}

func authBearerForUser(t *testing.T, userID int) string {
	t.Helper()
	bundle, err := service.CreateLoginSession(userID, "password", "127.0.0.1", "tenant-catalog-test")
	require.NoError(t, err)
	return "Bearer " + bundle.AccessToken
}

func doJSONRequest(t *testing.T, engine *gin.Engine, method, url, auth, body string, headers ...[2]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	} else {
		reader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, url, reader)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range headers {
		req.Header.Set(h[0], h[1])
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder
}

func decodeAPIJSON[T any](t *testing.T, recorder *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &out), recorder.Body.String())
	return out
}

func TestTenantCatalogAndChannelSameNameIsolation(t *testing.T) {
	engine, tenants, alphaUser, betaUser, _ := setupTenantCatalogRouterTest(t)
	alphaAuth := authBearerForUser(t, alphaUser.Id)
	betaAuth := authBearerForUser(t, betaUser.Id)

	// Both tenants create same-named vendors, models, prefill groups, channels & custom groups.
	type idResp struct {
		Success bool `json:"success"`
		Data    struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
	}
	alphaVendor := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/vendors/?tenant=alpha", alphaAuth, `{"name":"OpenAI","icon":"openai"}`))
	require.True(t, alphaVendor.Success)
	betaVendor := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/vendors/?tenant=beta", betaAuth, `{"name":"OpenAI","icon":"openai-beta"}`))
	require.True(t, betaVendor.Success)
	require.NotEqual(t, alphaVendor.Data.ID, betaVendor.Data.ID)

	alphaModel := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/models/?tenant=alpha", alphaAuth, fmt.Sprintf(`{"model_name":"gpt-4o","vendor_id":%d,"status":1,"name_rule":0}`, alphaVendor.Data.ID)))
	require.True(t, alphaModel.Success)
	betaModel := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/models/?tenant=beta", betaAuth, fmt.Sprintf(`{"model_name":"gpt-4o","vendor_id":%d,"status":1,"name_rule":0}`, betaVendor.Data.ID)))
	require.True(t, betaModel.Success)

	alphaPrefill := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/prefill_group/?tenant=alpha", alphaAuth, `{"name":"shared-prefill","type":"model","items":["gpt-4o"]}`))
	require.True(t, alphaPrefill.Success)
	betaPrefill := decodeAPIJSON[idResp](t, doJSONRequest(t, engine, http.MethodPost, "/api/prefill_group/?tenant=beta", betaAuth, `{"name":"shared-prefill","type":"model","items":["gpt-4o-mini"]}`))
	require.True(t, betaPrefill.Success)

	// Add channels with same model and same custom group "shared-group" as well as distinct tenant group.
	res := doJSONRequest(t, engine, http.MethodPost, "/api/channel/?tenant=alpha", alphaAuth, `{"mode":"single","channel":{"name":"alpha-ch","type":1,"key":"sk-alpha-only","base_url":"https://alpha.invalid","models":"gpt-4o,alpha-model","group":"shared-group,team-alpha"}}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	alphaChanResp := decodeAPIJSON[struct {
		Success bool `json:"success"`
		Data    struct {
			ID int `json:"id"`
		} `json:"data"`
	}](t, res)
	require.True(t, alphaChanResp.Success)

	res = doJSONRequest(t, engine, http.MethodPost, "/api/channel/?tenant=beta", betaAuth, `{"mode":"single","channel":{"name":"beta-ch","type":1,"key":"sk-beta-only","base_url":"https://beta.invalid","models":"gpt-4o,beta-model","group":"shared-group,team-beta"}}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	betaChanResp := decodeAPIJSON[struct {
		Success bool `json:"success"`
		Data    struct {
			ID int `json:"id"`
		} `json:"data"`
	}](t, res)
	require.True(t, betaChanResp.Success)

	// Verify channel cache selection isolates tenants cleanly.
	model.InitChannelCache()
	pickedAlpha, err := model.GetRandomSatisfiedChannelForTenant(tenants[1].ID, false, "shared-group", "gpt-4o", 0, nil)
	require.NoError(t, err)
	require.NotNil(t, pickedAlpha)
	assert.Equal(t, alphaChanResp.Data.ID, pickedAlpha.Id)

	pickedBeta, err := model.GetRandomSatisfiedChannelForTenant(tenants[2].ID, false, "shared-group", "gpt-4o", 0, nil)
	require.NoError(t, err)
	require.NotNil(t, pickedBeta)
	assert.Equal(t, betaChanResp.Data.ID, pickedBeta.Id)

	// Verify /api/group/, /api/channel/models_enabled, /api/user/models, /api/models/square_usage stay isolated.
	alphaGroups := doJSONRequest(t, engine, http.MethodGet, "/api/group/?tenant=alpha", alphaAuth, "")
	assert.Contains(t, alphaGroups.Body.String(), `"team-alpha"`)
	assert.NotContains(t, alphaGroups.Body.String(), `"team-beta"`)

	betaGroups := doJSONRequest(t, engine, http.MethodGet, "/api/group/?tenant=beta", betaAuth, "")
	assert.Contains(t, betaGroups.Body.String(), `"team-beta"`)
	assert.NotContains(t, betaGroups.Body.String(), `"team-alpha"`)

	alphaEnabled := doJSONRequest(t, engine, http.MethodGet, "/api/channel/models_enabled?tenant=alpha", alphaAuth, "")
	assert.Contains(t, alphaEnabled.Body.String(), `"alpha-model"`)
	assert.NotContains(t, alphaEnabled.Body.String(), `"beta-model"`)

	alphaUserModels := doJSONRequest(t, engine, http.MethodGet, "/api/user/models?tenant=alpha&group=team-alpha", alphaAuth, "")
	assert.Contains(t, alphaUserModels.Body.String(), `"alpha-model"`)
	assert.NotContains(t, alphaUserModels.Body.String(), `"beta-model"`)

	alphaSquare := doJSONRequest(t, engine, http.MethodGet, "/api/models/square_usage?tenant=alpha", alphaAuth, "")
	assert.Contains(t, alphaSquare.Body.String(), `"gpt-4o"`)
	assert.NotContains(t, alphaSquare.Body.String(), `"beta-model"`)

	// Delete alpha's abilities and repair only alpha -> beta's abilities must stay intact.
	require.NoError(t, model.DB.Where("tenant_id = ?", tenants[1].ID).Delete(&model.Ability{}).Error)
	success, fails, err := model.FixTenantAbility(tenants[1].ID, false)
	require.NoError(t, err)
	assert.Equal(t, 1, success)
	assert.Equal(t, 0, fails)

	var betaAbilities int64
	require.NoError(t, model.DB.Model(&model.Ability{}).Where("tenant_id = ?", tenants[2].ID).Count(&betaAbilities).Error)
	assert.Greater(t, betaAbilities, int64(0))
}

func TestTenantCatalogCrossTenantIDsAndTasksRejected(t *testing.T) {
	engine, tenants, alphaUser, betaUser, _ := setupTenantCatalogRouterTest(t)
	alphaAuth := authBearerForUser(t, alphaUser.Id)
	betaAuth := authBearerForUser(t, betaUser.Id)

	alphaVendor := &model.Vendor{TenantID: tenants[1].ID, Name: "OpenAI", Icon: "openai"}
	require.NoError(t, alphaVendor.Insert())
	alphaModel := &model.Model{TenantID: tenants[1].ID, ModelName: "alpha-gpt", VendorID: alphaVendor.Id, Status: 1}
	require.NoError(t, alphaModel.Insert())
	alphaPrefill := &model.PrefillGroup{TenantID: tenants[1].ID, Name: "alpha-pf", Type: "model", Items: model.JSONValue(`[]`)}
	require.NoError(t, alphaPrefill.Insert())
	alphaCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-ch", Type: 1, Key: "sk-alpha", Models: "alpha-gpt", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, alphaCh.Insert())
	betaCh := &model.Channel{TenantID: tenants[2].ID, Name: "beta-ch", Type: 1, Key: "sk-beta", Models: "beta-gpt", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, betaCh.Insert())
	betaModel := &model.Model{TenantID: tenants[2].ID, ModelName: "beta-gpt", Status: 1}
	require.NoError(t, betaModel.Insert())
	betaVendor := &model.Vendor{TenantID: tenants[2].ID, Name: "Anthropic"}
	require.NoError(t, betaVendor.Insert())

	assertFailure := func(rec *httptest.ResponseRecorder, desc string) {
		var body struct {
			Success bool `json:"success"`
		}
		if rec.Code == http.StatusOK {
			require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &body), desc)
			assert.False(t, body.Success, "%s unexpectedly succeeded: %s", desc, rec.Body.String())
		} else {
			assert.GreaterOrEqual(t, rec.Code, 400, "%s expected error status, got %d: %s", desc, rec.Code, rec.Body.String())
		}
	}

	// Cross-tenant channel actions & mixed batch actions must fail atomically.
	assertFailure(doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/%d?tenant=beta", alphaCh.Id), betaAuth, ""), "get cross-tenant channel")
	assertFailure(doJSONRequest(t, engine, http.MethodPut, "/api/channel/?tenant=beta", betaAuth, fmt.Sprintf(`{"id":%d,"name":"hijack"}`, alphaCh.Id)), "update cross-tenant channel")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/%d/status?tenant=beta", alphaCh.Id), betaAuth, `{"status":2}`), "status cross-tenant channel")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/channel/status/batch?tenant=beta", betaAuth, fmt.Sprintf(`{"ids":[%d,%d],"status":2}`, betaCh.Id, alphaCh.Id)), "mixed batch status")
	assertFailure(doJSONRequest(t, engine, http.MethodDelete, fmt.Sprintf("/api/channel/%d?tenant=beta", alphaCh.Id), betaAuth, ""), "delete cross-tenant channel")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/channel/batch?tenant=beta", betaAuth, fmt.Sprintf(`{"ids":[%d,%d]}`, betaCh.Id, alphaCh.Id)), "mixed batch delete")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/channel/batch/tag?tenant=beta", betaAuth, fmt.Sprintf(`{"ids":[%d,%d],"tag":"bad"}`, betaCh.Id, alphaCh.Id)), "mixed batch tag")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/copy/%d?tenant=beta", alphaCh.Id), betaAuth, ""), "copy cross-tenant channel")
	assertFailure(doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/fetch_models/%d?tenant=beta", alphaCh.Id), betaAuth, ""), "fetch models cross-tenant channel")

	// Beta channel and alpha channel must both remain intact and untouched.
	reloadedBetaCh, err := model.GetChannelById(betaCh.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusEnabled, reloadedBetaCh.Status)
	reloadedAlphaCh, err := model.GetChannelById(alphaCh.Id, false)
	require.NoError(t, err)
	assert.Equal(t, "alpha-ch", reloadedAlphaCh.Name)

	// Cross-tenant model, vendor_id, vendor ops, and prefill group must fail.
	assertFailure(doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/models/%d?tenant=beta", alphaModel.Id), betaAuth, ""), "get cross-tenant model")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/models/?tenant=beta", betaAuth, fmt.Sprintf(`{"model_name":"beta-cross-vendor","vendor_id":%d}`, alphaVendor.Id)), "create model with cross-tenant vendor")
	assertFailure(doJSONRequest(t, engine, http.MethodPut, "/api/models/?tenant=beta", betaAuth, fmt.Sprintf(`{"id":%d,"model_name":"hijack","status":1}`, alphaModel.Id)), "update cross-tenant model")
	assertFailure(doJSONRequest(t, engine, http.MethodPut, "/api/models/?tenant=beta&status_only=true", betaAuth, fmt.Sprintf(`{"id":%d,"status":0}`, alphaModel.Id)), "status_only cross-tenant model")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/models/delete?tenant=beta", betaAuth, fmt.Sprintf(`{"model_ids":[%d,%d]}`, betaModel.Id, alphaModel.Id)), "mixed batch delete model")
	assertFailure(doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/vendors/%d?tenant=beta", alphaVendor.Id), betaAuth, ""), "get cross-tenant vendor")
	assertFailure(doJSONRequest(t, engine, http.MethodPut, "/api/vendors/?tenant=beta", betaAuth, fmt.Sprintf(`{"id":%d,"name":"Hijack"}`, alphaVendor.Id)), "update cross-tenant vendor")
	assertFailure(doJSONRequest(t, engine, http.MethodDelete, fmt.Sprintf("/api/vendors/%d?tenant=beta", alphaVendor.Id), betaAuth, ""), "delete cross-tenant vendor")
	assertFailure(doJSONRequest(t, engine, http.MethodPost, "/api/vendors/operations/preview?tenant=beta", betaAuth, fmt.Sprintf(`{"action":"merge","vendor_ids":[%d],"target_vendor_id":%d}`, betaVendor.Id, alphaVendor.Id)), "merge cross-tenant vendor preview")
	assertFailure(doJSONRequest(t, engine, http.MethodPut, "/api/prefill_group/?tenant=beta", betaAuth, fmt.Sprintf(`{"id":%d,"name":"hijack","type":"model","items":[]}`, alphaPrefill.Id)), "update cross-tenant prefill")
	assertFailure(doJSONRequest(t, engine, http.MethodDelete, fmt.Sprintf("/api/prefill_group/%d?tenant=beta", alphaPrefill.Id), betaAuth, ""), "delete cross-tenant prefill")

	// System task active keys and lookup must stay isolated across tenants.
	alphaTask, created, err := service.EnqueueSystemTaskForTenant(tenants[1].ID, false, model.SystemTaskTypeChannelBalance, nil)
	require.NoError(t, err)
	require.True(t, created)
	betaTask, created, err := service.EnqueueSystemTaskForTenant(tenants[2].ID, false, model.SystemTaskTypeChannelBalance, nil)
	require.NoError(t, err)
	require.True(t, created)
	assert.NotEqual(t, alphaTask.TaskID, betaTask.TaskID)
	assert.Equal(t, fmt.Sprintf("%s:t:%d", model.SystemTaskTypeChannelBalance, tenants[1].ID), *alphaTask.ActiveKey)

	assertFailure(doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/update_balance/task/%s?tenant=beta", alphaTask.TaskID), betaAuth, ""), "get cross-tenant balance task")
	recSysTask := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/system-task/%s?tenant=beta", alphaTask.TaskID), betaAuth, "")
	assert.Equal(t, http.StatusNotFound, recSysTask.Code)
	recAlphaSysTask := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/system-task/%s?tenant=alpha", alphaTask.TaskID), alphaAuth, "")
	assert.Equal(t, http.StatusOK, recAlphaSysTask.Code)

	// Public /api/user/groups must reject invalid or disabled explicit tenant selectors.
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/user/groups?tenant=does-not-exist", "", "").Code)
	assert.Equal(t, http.StatusForbidden, doJSONRequest(t, engine, http.MethodGet, "/api/user/groups?tenant=disabled", "", "").Code)
	assert.Equal(t, http.StatusOK, doJSONRequest(t, engine, http.MethodGet, "/api/user/groups?tenant=alpha", "", "").Code)
}

func TestTenantChannelAuthzAndKeyDisclosureIsolation(t *testing.T) {
	engine, tenants, _, _, dualRoot := setupTenantCatalogRouterTest(t)
	dualAuth := authBearerForUser(t, dualRoot.Id)

	// Tenant Admin permission check uses tenant Casbin policy rather than global role.
	tenantAdmin := &model.User{Username: "tenant-admin", AffCode: "ta", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(tenantAdmin).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: tenantAdmin.Id, Role: common.RoleAdminUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	adminAuth := authBearerForUser(t, tenantAdmin.Id)

	createBody := `{"mode":"single","channel":{"name":"perm-ch","type":1,"key":"sk-perm","base_url":"https://example.invalid","models":"gpt-4o","group":"default"}}`
	recDenied := doJSONRequest(t, engine, http.MethodPost, "/api/channel/?tenant=alpha", adminAuth, createBody)
	assert.Equal(t, http.StatusForbidden, recDenied.Code)

	require.NoError(t, authz.SetTenantUserPermissionsInTx(model.DB, tenants[1].ID, tenantAdmin.Id, authz.PermissionsMap{
		authz.ResourceChannel: {authz.ActionSensitiveWrite: true},
	}))
	recAllowed := doJSONRequest(t, engine, http.MethodPost, "/api/channel/?tenant=alpha", adminAuth, createBody)
	require.Equal(t, http.StatusOK, recAllowed.Code)
	assert.Contains(t, recAllowed.Body.String(), `"success":true`)

	// Step-up key disclosure: enroll TOTP on dualRoot, create one channel per tenant.
	require.NoError(t, model.DB.Create(&model.TwoFA{UserId: dualRoot.Id, IsEnabled: true, Secret: "JBSWY3DPEHPK3PXP"}).Error)
	alphaCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-secret-ch", Type: 1, Key: "sk-alpha-super-secret", Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	betaCh := &model.Channel{TenantID: tenants[2].ID, Name: "beta-secret-ch", Type: 1, Key: "sk-beta-super-secret", Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, alphaCh.Insert())
	require.NoError(t, betaCh.Insert())

	var sess model.UserSession
	require.NoError(t, model.DB.Where("user_id = ?", dualRoot.Id).Order("created_at desc").First(&sess).Error)
	identity := service.AuthIdentity{
		UserID:          dualRoot.Id,
		SessionID:       sess.SID,
		UserAuthVersion: dualRoot.AuthVersion,
		SessionVersion:  sess.Version,
	}

	alphaCtx := []byte(fmt.Sprintf(`{"channel_id":%d,"tenant_id":%d}`, alphaCh.Id, tenants[1].ID))
	alphaBinding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeChannelKeyRead, Context: alphaCtx})
	require.NoError(t, err)
	alphaProof, _, err := service.IssueSecurityProof(identity, "2fa", alphaBinding)
	require.NoError(t, err)

	// Replaying alpha's proof in beta must fail at verification middleware.
	replayRec := doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/%d/key?tenant=beta", alphaCh.Id), dualAuth, "", [2]string{"X-Security-Proof", alphaProof})
	assert.Equal(t, http.StatusForbidden, replayRec.Code)
	assert.NotContains(t, replayRec.Body.String(), "sk-alpha-super-secret")

	// Obtaining a valid proof inside beta for alpha's channel ID must fail channel ownership check without disclosing key.
	betaBinding, err := service.BindVerificationOperation(service.VerificationOperation{
		Scope:   service.VerificationScopeChannelKeyRead,
		Context: []byte(fmt.Sprintf(`{"channel_id":%d,"tenant_id":%d}`, alphaCh.Id, tenants[2].ID)),
	})
	require.NoError(t, err)
	betaProofForAlphaCh, _, err := service.IssueSecurityProof(identity, "2fa", betaBinding)
	require.NoError(t, err)
	crossOwnerRec := doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/%d/key?tenant=beta", alphaCh.Id), dualAuth, "", [2]string{"X-Security-Proof", betaProofForAlphaCh})
	assert.NotContains(t, crossOwnerRec.Body.String(), "sk-alpha-super-secret")
	assert.Contains(t, crossOwnerRec.Body.String(), `"success":false`)

	// Valid proof inside alpha succeeds and writes audit with target tenant and without secret key.
	alphaOK := doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/channel/%d/key?tenant=alpha", alphaCh.Id), dualAuth, "", [2]string{"X-Security-Proof", alphaProof})
	require.Equal(t, http.StatusOK, alphaOK.Code)
	assert.Contains(t, alphaOK.Body.String(), "sk-alpha-super-secret")

	var audit model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "channel.key_view").Order("id desc").First(&audit).Error)
	auditBytes, err := common.Marshal(audit.Other)
	require.NoError(t, err)
	assert.Contains(t, string(auditBytes), fmt.Sprintf(`"target_tenant_id":%d`, tenants[1].ID))
	assert.Contains(t, string(auditBytes), `"target_tenant_slug":"alpha"`)
	assert.NotContains(t, string(auditBytes), "sk-alpha-super-secret")
}

func TestTenantChannelTestFetchModelsAndBalanceUseOwningChannel(t *testing.T) {
	engine, tenants, alphaUser, betaUser, _ := setupTenantCatalogRouterTest(t)
	prevSelfUse := operation_setting.SelfUseModeEnabled
	operation_setting.SelfUseModeEnabled = true
	t.Cleanup(func() {
		operation_setting.SelfUseModeEnabled = prevSelfUse
	})
	alphaAuth := authBearerForUser(t, alphaUser.Id)
	betaAuth := authBearerForUser(t, betaUser.Id)

	var alphaRequests, betaRequests []string
	alphaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alphaRequests = append(alphaRequests, r.URL.Path+"|"+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"alpha-only-model"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-a","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		case "/v1/dashboard/billing/subscription":
			_, _ = w.Write([]byte(`{"hard_limit_usd":20,"has_payment_method":true}`))
		case "/v1/dashboard/billing/usage":
			_, _ = w.Write([]byte(`{"total_usage":500}`))
		}
	}))
	defer alphaServer.Close()

	betaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		betaRequests = append(betaRequests, r.URL.Path+"|"+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"beta-only-model"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl-b","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		case "/v1/dashboard/billing/subscription":
			_, _ = w.Write([]byte(`{"hard_limit_usd":50,"has_payment_method":true}`))
		case "/v1/dashboard/billing/usage":
			_, _ = w.Write([]byte(`{"total_usage":1000}`))
		}
	}))
	defer betaServer.Close()

	alphaCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-upstream", Type: 1, Key: "sk-alpha-live", BaseURL: &alphaServer.URL, Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	betaCh := &model.Channel{TenantID: tenants[2].ID, Name: "beta-upstream", Type: 1, Key: "sk-beta-live", BaseURL: &betaServer.URL, Models: "gpt-4o", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, alphaCh.Insert())
	require.NoError(t, betaCh.Insert())
	model.InitChannelCache()

	fetchAlpha := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/fetch_models/%d?tenant=alpha", alphaCh.Id), alphaAuth, "")
	assert.Contains(t, fetchAlpha.Body.String(), "alpha-only-model")
	assert.NotContains(t, fetchAlpha.Body.String(), "beta-only-model")

	fetchBeta := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/fetch_models/%d?tenant=beta", betaCh.Id), betaAuth, "")
	assert.Contains(t, fetchBeta.Body.String(), "beta-only-model")
	assert.NotContains(t, fetchBeta.Body.String(), "alpha-only-model")

	testAlpha := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/test/%d?tenant=alpha&model=gpt-4o", alphaCh.Id), alphaAuth, "")
	assert.Contains(t, testAlpha.Body.String(), `"success":true`)

	balAlpha := doJSONRequest(t, engine, http.MethodGet, fmt.Sprintf("/api/channel/update_balance/%d?tenant=alpha", alphaCh.Id), alphaAuth, "")
	assert.Contains(t, balAlpha.Body.String(), `"balance":15`)

	assert.True(t, slices.Contains(alphaRequests, "/v1/models|Bearer sk-alpha-live"))
	assert.True(t, slices.Contains(alphaRequests, "/v1/chat/completions|Bearer sk-alpha-live"))
	assert.True(t, slices.Contains(alphaRequests, "/v1/dashboard/billing/subscription|Bearer sk-alpha-live"))
	assert.True(t, slices.Contains(betaRequests, "/v1/models|Bearer sk-beta-live"))
	for _, entry := range alphaRequests {
		assert.NotContains(t, entry, "sk-beta-live")
	}
	for _, entry := range betaRequests {
		assert.NotContains(t, entry, "sk-alpha-live")
	}
}

func TestTenantSubscriptionManagementAndFunding(t *testing.T) {
	engine, tenants, alpha, beta, shared := setupTenantCatalogRouterTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SubscriptionPlan{}, &model.SubscriptionOrder{}, &model.UserSubscription{}, &model.SubscriptionPreConsumeRecord{}, &model.TopUp{}))
	require.NoError(t, model.PurgeSubscriptionPlanCache())
	payment := operation_setting.GetPaymentSetting()
	oldPayment := *payment
	payment.ComplianceConfirmed = true
	payment.ComplianceTermsVersion = operation_setting.CurrentComplianceTermsVersion
	t.Cleanup(func() { *payment = oldPayment; _ = model.PurgeSubscriptionPlanCache() })
	alphaAuth, betaAuth, sharedAuth := authBearerForUser(t, alpha.Id), authBearerForUser(t, beta.Id), authBearerForUser(t, shared.Id)
	for _, tid := range []int{tenants[1].ID, tenants[2].ID} {
		require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tid, UserID: shared.Id, Quota: 1000000, BillingPreference: "subscription_only"}).Error)
	}
	type envelope struct {
		Success bool                   `json:"success"`
		Data    model.SubscriptionPlan `json:"data"`
	}
	created := make([]model.SubscriptionPlan, 0, 2)
	for _, entry := range []struct{ auth, slug string }{{alphaAuth, "alpha"}, {betaAuth, "beta"}} {
		rec := doJSONRequest(t, engine, http.MethodPost, "/api/subscription/admin/plans?tenant="+entry.slug, entry.auth, `{"plan":{"title":"same title","price_amount":1,"total_amount":100,"duration_unit":"month","duration_value":1,"enabled":true}}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		env := decodeAPIJSON[envelope](t, rec)
		require.True(t, env.Success, rec.Body.String())
		created = append(created, env.Data)
	}
	rec := doJSONRequest(t, engine, http.MethodGet, "/api/subscription/admin/plans?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"id":%d`, created[0].Id))
	assert.NotContains(t, rec.Body.String(), fmt.Sprintf(`"id":%d`, created[1].Id))
	rec = doJSONRequest(t, engine, http.MethodPatch, fmt.Sprintf("/api/subscription/admin/plans/%d?tenant=alpha", created[1].Id), alphaAuth, `{"enabled":false}`)
	assert.False(t, decodeAPIJSON[envelope](t, rec).Success)
	rec = doJSONRequest(t, engine, http.MethodPost, "/api/subscription/balance/pay?tenant=alpha", sharedAuth, fmt.Sprintf(`{"plan_id":%d}`, created[1].Id))
	assert.False(t, decodeAPIJSON[envelope](t, rec).Success)
	for i, slug := range []string{"alpha", "beta"} {
		rec = doJSONRequest(t, engine, http.MethodPost, "/api/subscription/balance/pay?tenant="+slug, sharedAuth, fmt.Sprintf(`{"plan_id":%d}`, created[i].Id))
		require.True(t, decodeAPIJSON[envelope](t, rec).Success, rec.Body.String())
	}
	subsA, err := model.GetAllUserSubscriptions(shared.Id, tenants[1].ID)
	require.NoError(t, err)
	require.Len(t, subsA, 1)
	subsB, err := model.GetAllUserSubscriptions(shared.Id, tenants[2].ID)
	require.NoError(t, err)
	require.Len(t, subsB, 1)
	token := model.Token{UserId: shared.Id, Key: "subscription-funding-token", Name: "funding", Status: common.TokenStatusEnabled, RemainQuota: 1000, TenantID: tenants[1].ID}
	require.NoError(t, model.DB.Create(&token).Error)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{TenantID: tenants[1].ID, TenantSlug: "alpha", UserId: shared.Id, RequestId: "funding-request", TokenId: token.Id, TokenKey: token.Key, ForcePreConsume: true}
	session, apiErr := service.NewBillingSession(c, info, 10)
	require.Nil(t, apiErr)
	require.Equal(t, service.BillingSourceSubscription, info.BillingSource)
	require.NoError(t, session.ReserveBeforeSubmit(20))
	require.NoError(t, session.Settle(25))
	require.NoError(t, session.Settle(25))
	var a, b model.UserSubscription
	require.NoError(t, model.DB.First(&a, subsA[0].Subscription.Id).Error)
	require.NoError(t, model.DB.First(&b, subsB[0].Subscription.Id).Error)
	assert.EqualValues(t, 25, a.AmountUsed)
	assert.Zero(t, b.AmountUsed)
	var updatedToken model.Token
	require.NoError(t, model.DB.First(&updatedToken, token.Id).Error)
	assert.Equal(t, 975, updatedToken.RemainQuota)
	rec = doJSONRequest(t, engine, http.MethodPost, fmt.Sprintf("/api/subscription/admin/user_subscriptions/%d/invalidate?tenant=alpha", b.Id), alphaAuth, "")
	assert.False(t, decodeAPIJSON[envelope](t, rec).Success)
	rec = doJSONRequest(t, engine, http.MethodGet, "/api/subscription/self?tenant=beta", sharedAuth, "")
	assert.Contains(t, rec.Body.String(), fmt.Sprintf(`"plan_id":%d`, created[1].Id))
	assert.NotContains(t, rec.Body.String(), fmt.Sprintf(`"plan_id":%d`, created[0].Id))
	// A tenant root has no authority over the other tenant's normal entry points.
	rec = doJSONRequest(t, engine, http.MethodGet, "/api/subscription/admin/plans?tenant=beta", alphaAuth, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestTenantPublicPricingIsolation(t *testing.T) {
	engine, tenants, _, _, _ := setupTenantCatalogRouterTest(t)
	model.InvalidatePricingCache()
	t.Cleanup(model.InvalidatePricingCache)

	defaultCh := &model.Channel{TenantID: tenants[0].ID, Name: "default-ch", Type: 1, Key: "sk-default", Models: "default-only-model", Group: "default", Status: common.ChannelStatusEnabled}
	alphaCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-ch", Type: 1, Key: "sk-alpha", Models: "alpha-only-model", Group: "default", Status: common.ChannelStatusEnabled}
	betaCh := &model.Channel{TenantID: tenants[2].ID, Name: "beta-ch", Type: 1, Key: "sk-beta", Models: "beta-only-model", Group: "default", Status: common.ChannelStatusEnabled}
	require.NoError(t, defaultCh.Insert())
	require.NoError(t, alphaCh.Insert())
	require.NoError(t, betaCh.Insert())
	model.InitChannelCache()
	model.InvalidatePricingCache()

	// Default tenant (both bare URL and ?tenant=default) shows only default-only-model.
	for _, url := range []string{"/api/pricing", "/api/pricing?tenant=default"} {
		rec := doJSONRequest(t, engine, http.MethodGet, url, "", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "default-only-model")
		assert.NotContains(t, rec.Body.String(), "alpha-only-model")
		assert.NotContains(t, rec.Body.String(), "beta-only-model")
	}

	// Tenant alpha shows only alpha-only-model.
	recAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/pricing?tenant=alpha", "", "")
	require.Equal(t, http.StatusOK, recAlpha.Code, recAlpha.Body.String())
	assert.Contains(t, recAlpha.Body.String(), "alpha-only-model")
	assert.NotContains(t, recAlpha.Body.String(), "default-only-model")
	assert.NotContains(t, recAlpha.Body.String(), "beta-only-model")

	// Tenant beta shows only beta-only-model.
	recBeta := doJSONRequest(t, engine, http.MethodGet, "/api/pricing?tenant=beta", "", "")
	require.Equal(t, http.StatusOK, recBeta.Code, recBeta.Body.String())
	assert.Contains(t, recBeta.Body.String(), "beta-only-model")
	assert.NotContains(t, recBeta.Body.String(), "alpha-only-model")
}

func TestTenantAsyncTaskPlaygroundAndRatioConfigRoutes(t *testing.T) {
	engine, tenants, alphaUser, _, _ := setupTenantCatalogRouterTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Task{}, &model.Midjourney{}))
	alphaAuth := authBearerForUser(t, alphaUser.Id)

	// 1. Tenant admin (common user globally) can access /api/task?tenant=alpha and /api/authz/catalog?tenant=alpha without privilege downgrade.
	taskRec := doJSONRequest(t, engine, http.MethodGet, "/api/task?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, taskRec.Code, taskRec.Body.String())
	authzRec := doJSONRequest(t, engine, http.MethodGet, "/api/authz/catalog?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, authzRec.Code, authzRec.Body.String())

	// 2. Non-default tenant API key accessing /v1/videos/* is not blocked by TENANT_SCOPE_UNAVAILABLE.
	alphaKey := &model.Token{
		TenantID:       tenants[1].ID,
		UserId:         alphaUser.Id,
		Key:            "alpha-video-key-0123456789abcdef",
		Name:           "alpha-video-key",
		Status:         common.TokenStatusEnabled,
		UnlimitedQuota: true,
	}
	require.NoError(t, alphaKey.Insert())
	videoRec := doJSONRequest(t, engine, http.MethodGet, "/v1/videos/missing-id", "Bearer sk-"+alphaKey.Key, "")
	assert.NotContains(t, videoRec.Body.String(), "TENANT_SCOPE_UNAVAILABLE")

	// 3. Non-default tenant /pg/chat/completions?tenant=alpha is allowed past tenant middleware.
	pgRec := doJSONRequest(t, engine, http.MethodPost, "/pg/chat/completions?tenant=alpha", alphaAuth, `{}`)
	assert.NotEqual(t, http.StatusForbidden, pgRec.Code, pgRec.Body.String())
	assert.NotContains(t, pgRec.Body.String(), "TENANT_SCOPE_UNAVAILABLE")

	// 4. /api/ratio_config isolates tenant pricing options from global ratio_setting.
	prevExpose := ratio_setting.IsExposeRatioEnabled()
	prevGlobalRatio := ratio_setting.GetModelRatioCopy()
	ratio_setting.SetExposeRatioEnabled(true)
	ratio_setting.InvalidateExposedDataCache()
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"default-global-model":1.5}`))
	ratio_setting.InvalidateExposedDataCache()
	t.Cleanup(func() {
		ratio_setting.SetExposeRatioEnabled(prevExpose)
		if raw, err := common.Marshal(prevGlobalRatio); err == nil {
			_ = ratio_setting.UpdateModelRatioByJSONString(string(raw))
		}
		ratio_setting.InvalidateExposedDataCache()
	})
	require.NoError(t, model.DB.Create(&model.TenantOption{
		TenantID: tenants[1].ID,
		Key:      "ModelRatio",
		Value:    `{"alpha-ratio-model":2.5}`,
	}).Error)

	defaultRatioRec := doJSONRequest(t, engine, http.MethodGet, "/api/ratio_config", "", "")
	require.Equal(t, http.StatusOK, defaultRatioRec.Code, defaultRatioRec.Body.String())
	assert.Contains(t, defaultRatioRec.Body.String(), "default-global-model")
	assert.NotContains(t, defaultRatioRec.Body.String(), "alpha-ratio-model")

	alphaRatioRec := doJSONRequest(t, engine, http.MethodGet, "/api/ratio_config?tenant=alpha", "", "")
	require.Equal(t, http.StatusOK, alphaRatioRec.Code, alphaRatioRec.Body.String())
	assert.Contains(t, alphaRatioRec.Body.String(), "alpha-ratio-model")
	assert.NotContains(t, alphaRatioRec.Body.String(), "default-global-model")
}
