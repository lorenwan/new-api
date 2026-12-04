package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTenantPricingManagementAndSyncRelayEndToEnd(t *testing.T) {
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
		&model.TwoFABackupCode{},
		&model.PasskeyCredential{},
		&model.CasbinRule{},
		&model.AuthzRole{},
		&model.Option{},
		&model.TenantOption{},
		&model.SubscriptionPlan{},
		&model.SubscriptionOrder{},
		&model.UserSubscription{},
		&model.SubscriptionPreConsumeRecord{},
	))
	require.NoError(t, i18n.Init())
	require.NoError(t, authz.Init(model.DB))
	model.CaptureTenantOptionDefaults()

	origLogConsume := common.LogConsumeEnabled
	origDataExport := common.DataExportEnabled
	origRetryTimes := common.RetryTimes
	origRateLimitEnabled := setting.ModelRequestRateLimitEnabled
	origRateLimitCount := setting.ModelRequestRateLimitCount
	origRateLimitSuccessCount := setting.ModelRequestRateLimitSuccessCount
	origRateLimitDuration := setting.ModelRequestRateLimitDurationMinutes
	affinityPtr := operation_setting.GetChannelAffinitySetting()
	origAffinity := *affinityPtr

	common.LogConsumeEnabled = true
	common.DataExportEnabled = true
	common.RetryTimes = 2
	t.Cleanup(func() {
		common.LogConsumeEnabled = origLogConsume
		common.DataExportEnabled = origDataExport
		common.RetryTimes = origRetryTimes
		setting.ModelRequestRateLimitEnabled = origRateLimitEnabled
		setting.ModelRequestRateLimitCount = origRateLimitCount
		setting.ModelRequestRateLimitSuccessCount = origRateLimitSuccessCount
		setting.ModelRequestRateLimitDurationMinutes = origRateLimitDuration
		*affinityPtr = origAffinity
		service.ClearChannelAffinityCacheAll()
		model.CacheQuotaDataLock.Lock()
		model.CacheQuotaData = make(map[string]*model.QuotaData)
		model.CacheQuotaDataLock.Unlock()
	})

	model.CacheQuotaDataLock.Lock()
	model.CacheQuotaData = make(map[string]*model.QuotaData)
	model.CacheQuotaDataLock.Unlock()

	tenants := []model.Tenant{
		{Slug: "default", Name: "Default", Status: common.UserStatusEnabled},
		{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled},
		{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled},
	}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
	}

	alphaRoot := &model.User{Username: "alpha-root", AffCode: "ar1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	betaRoot := &model.User{Username: "beta-root", AffCode: "br1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	caller := &model.User{Username: "shared-caller", AffCode: "sc1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", Quota: 1_000_000, UsedQuota: 0, AuthVersion: 1}
	for _, u := range []*model.User{alphaRoot, betaRoot, caller} {
		require.NoError(t, model.DB.Create(u).Error)
	}

	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: alphaRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: betaRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[0].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)

	const initQuota = 1_000_000
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[1].ID, UserID: caller.Id, Quota: initQuota, UsedQuota: 0}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[2].ID, UserID: caller.Id, Quota: initQuota, UsedQuota: 0}).Error)

	var alphaVipHits, alphaDefaultHits, betaFailCount, betaHits atomic.Int64
	upstreamHandler := func(hits *atomic.Int64, failRemaining *atomic.Int64, failOnVip bool, replyTag string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/pricing" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":true,"data":[{"model_name":"gpt-shared","quota_type":0,"model_ratio":2.5}],"group_ratio":{"default":1}}`))
				return
			}
			hits.Add(1)
			if failRemaining != nil {
				for {
					cur := failRemaining.Load()
					if cur <= 0 {
						break
					}
					if failRemaining.CompareAndSwap(cur, cur-1) {
						http.Error(w, `{"error":{"message":"upstream failure"}}`, http.StatusInternalServerError)
						return
					}
				}
			}
			if failOnVip {
				http.Error(w, `{"error":{"message":"vip group down"}}`, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"cmpl-%s","object":"chat.completion","model":"gpt-shared","choices":[{"index":0,"message":{"role":"assistant","content":"ok-%s"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`, replyTag, replyTag)
		}))
	}

	alphaVipSrv := upstreamHandler(&alphaVipHits, nil, false, "alpha-vip")
	t.Cleanup(alphaVipSrv.Close)
	alphaDefSrv := upstreamHandler(&alphaDefaultHits, nil, false, "alpha-default")
	t.Cleanup(alphaDefSrv.Close)
	alphaDefSrv2 := upstreamHandler(&alphaDefaultHits, nil, false, "alpha-default-2")
	t.Cleanup(alphaDefSrv2.Close)
	betaSrv := upstreamHandler(&betaHits, &betaFailCount, false, "beta")
	t.Cleanup(betaSrv.Close)
	betaSrv2 := upstreamHandler(&betaHits, nil, false, "beta-2")
	t.Cleanup(betaSrv2.Close)

	alphaVipCh := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-vip", Type: 1, Key: "sk-avip", BaseURL: &alphaVipSrv.URL, Models: "gpt-shared,expr-shared,retry-model", Group: "vip", Priority: common.GetPointer(int64(10)), Status: common.ChannelStatusEnabled}
	alphaDefCh1 := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-def-1", Type: 1, Key: "sk-adef1", BaseURL: &alphaDefSrv.URL, Models: "gpt-shared,expr-shared,retry-model,affinity-model", Group: "default", Priority: common.GetPointer(int64(5)), Status: common.ChannelStatusEnabled}
	alphaDefCh2 := &model.Channel{TenantID: tenants[1].ID, Name: "alpha-def-2", Type: 1, Key: "sk-adef2", BaseURL: &alphaDefSrv2.URL, Models: "affinity-model", Group: "default", Priority: common.GetPointer(int64(5)), Status: common.ChannelStatusEnabled}
	betaCh1 := &model.Channel{TenantID: tenants[2].ID, Name: "beta-1", Type: 1, Key: "sk-b1", BaseURL: &betaSrv.URL, Models: "gpt-shared,expr-shared,affinity-model", Group: "default,vip", Priority: common.GetPointer(int64(10)), Status: common.ChannelStatusEnabled}
	betaCh2 := &model.Channel{TenantID: tenants[2].ID, Name: "beta-2", Type: 1, Key: "sk-b2", BaseURL: &betaSrv2.URL, Models: "affinity-model", Group: "default", Priority: common.GetPointer(int64(1)), Status: common.ChannelStatusEnabled}
	for _, ch := range []*model.Channel{alphaVipCh, alphaDefCh1, alphaDefCh2, betaCh1, betaCh2} {
		require.NoError(t, ch.Insert())
	}
	model.InitChannelCache()

	engine := gin.New()
	SetApiRouter(engine)
	SetRelayRouter(engine)

	alphaAuth := authBearerForUser(t, alphaRoot.Id)
	betaAuth := authBearerForUser(t, betaRoot.Id)
	callerAuth := authBearerForUser(t, caller.Id)

	// 1. Permission gate and pricing configuration isolation for Alpha & Beta.
	denied := doJSONRequest(t, engine, http.MethodGet, "/api/option/model_pricing?tenant=alpha", callerAuth, "")
	assert.Equal(t, http.StatusForbidden, denied.Code)

	getSnapshot := func(auth, slug string, models ...string) model.ModelPricingSnapshot {
		q := "?tenant=" + slug
		for _, m := range models {
			q += "&model=" + m
		}
		rec := doJSONRequest(t, engine, http.MethodGet, "/api/option/model_pricing"+q, auth, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var env struct {
			Success bool                       `json:"success"`
			Data    model.ModelPricingSnapshot `json:"data"`
		}
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &env))
		require.True(t, env.Success)
		return env.Data
	}

	snapA := getSnapshot(alphaAuth, "alpha", "gpt-shared", "expr-shared", "affinity-model")
	snapB := getSnapshot(betaAuth, "beta", "gpt-shared", "expr-shared", "affinity-model")
	require.Len(t, snapA.Entries, 3)
	require.Len(t, snapB.Entries, 3)

	versionByModel := func(snap model.ModelPricingSnapshot) map[string]string {
		out := make(map[string]string, len(snap.Entries))
		for _, entry := range snap.Entries {
			out[entry.ModelName] = entry.Version
		}
		return out
	}
	verA := versionByModel(snapA)
	verB := versionByModel(snapB)

	patchA := doJSONRequest(t, engine, http.MethodPatch, "/api/option/model_pricing?tenant=alpha", alphaAuth, fmt.Sprintf(`{"changes":[{"model_name":"gpt-shared","expected_version":%q,"pricing":{"ModelRatio":2,"CompletionRatio":2}},{"model_name":"expr-shared","expected_version":%q,"pricing":{"billing_setting.billing_mode":"tiered_expr","billing_setting.billing_expr":"tier(\"base\", p * 4 + c * 8)"}},{"model_name":"affinity-model","expected_version":%q,"pricing":{"ModelRatio":1,"CompletionRatio":1}}]}`, verA["gpt-shared"], verA["expr-shared"], verA["affinity-model"]))
	require.Equal(t, http.StatusOK, patchA.Code, patchA.Body.String())

	// Version conflict rejection on Beta when reusing empty version after update, or mismatched version.
	patchB := doJSONRequest(t, engine, http.MethodPatch, "/api/option/model_pricing?tenant=beta", betaAuth, fmt.Sprintf(`{"changes":[{"model_name":"gpt-shared","expected_version":%q,"pricing":{"ModelRatio":5,"CompletionRatio":1}},{"model_name":"expr-shared","expected_version":%q,"pricing":{"billing_setting.billing_mode":"tiered_expr","billing_setting.billing_expr":"tier(\"request\", fixed(0.5))"}},{"model_name":"affinity-model","expected_version":%q,"pricing":{"ModelRatio":1,"CompletionRatio":1}}]}`, verB["gpt-shared"], verB["expr-shared"], verB["affinity-model"]))
	require.Equal(t, http.StatusOK, patchB.Code, patchB.Body.String())

	// Stale version fails with 409 Conflict.
	conflictRec := doJSONRequest(t, engine, http.MethodPatch, "/api/option/model_pricing?tenant=alpha", alphaAuth, fmt.Sprintf(`{"changes":[{"model_name":"gpt-shared","expected_version":%q,"pricing":{"ModelRatio":9}}]}`, verA["gpt-shared"]))
	assert.Equal(t, http.StatusConflict, conflictRec.Code)

	// Preview and conversion reflect each tenant's own rules without touching global defaults.
	prevA := doJSONRequest(t, engine, http.MethodPost, "/api/option/model_pricing/preview?tenant=alpha", alphaAuth, `{"model_name":"gpt-shared","pricing":{"ModelRatio":3}}`)
	require.Equal(t, http.StatusOK, prevA.Code, prevA.Body.String())
	convA := doJSONRequest(t, engine, http.MethodPost, "/api/option/model_pricing/convert?tenant=alpha", alphaAuth, `{"model_name":"gpt-shared","pricing":{"ModelRatio":2,"CompletionRatio":2}}`)
	require.Equal(t, http.StatusOK, convA.Code, convA.Body.String())
	assert.Contains(t, convA.Body.String(), "p * 4")

	// Tenant A syncable channels only include Alpha channels + presets, never Beta channels.
	syncChRec := doJSONRequest(t, engine, http.MethodGet, "/api/ratio_sync/channels?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, syncChRec.Code, syncChRec.Body.String())
	assert.Contains(t, syncChRec.Body.String(), "alpha-vip")
	assert.NotContains(t, syncChRec.Body.String(), "beta-1")

	// Cross-tenant ratio_sync fetch cannot target Beta's channel ID.
	crossSyncRec := doJSONRequest(t, engine, http.MethodPost, "/api/ratio_sync/fetch?tenant=alpha", alphaAuth, fmt.Sprintf(`{"channel_ids":[%d]}`, betaCh1.Id))
	assert.NotEqual(t, http.StatusOK, crossSyncRec.Code)

	// Group ratios, usable groups, and auto groups configured separately per tenant.
	for _, opt := range []struct {
		tenant, key, value string
	}{
		{"alpha", "GroupRatio", `{"default":1,"vip":2}`},
		{"alpha", "UserUsableGroups", `{"default":"Default","vip":"VIP","auto":"Auto"}`},
		{"alpha", "AutoGroups", `["vip","default"]`},
		{"beta", "GroupRatio", `{"default":1,"vip":1}`},
		{"beta", "UserUsableGroups", `{"default":"Default","vip":"VIP"}`},
		{"beta", "AutoGroups", `["default"]`},
	} {
		body, err := common.Marshal(map[string]any{"key": opt.key, "value": opt.value})
		require.NoError(t, err)
		auth := alphaAuth
		if opt.tenant == "beta" {
			auth = betaAuth
		}
		rec := doJSONRequest(t, engine, http.MethodPut, "/api/option/?tenant="+opt.tenant, auth, string(body))
		require.Equal(t, http.StatusOK, rec.Code, "%s %s: %s", opt.tenant, opt.key, rec.Body.String())
	}

	// Token group authorization rejects unavailable auto_groups on creation and unauthorized groups at relay time.
	badAutoTokenRec := doJSONRequest(t, engine, http.MethodPost, "/api/token/?tenant=alpha", callerAuth, `{"name":"bad-auto","group":"auto","auto_groups":["nonexistent"],"unlimited_quota":true}`)
	assert.Contains(t, badAutoTokenRec.Body.String(), `"success":false`)
	keyBetaAutoGroup := &model.Token{UserId: caller.Id, Key: "rbetaauto0123456789abcdef0123456789abcdef01", Status: common.TokenStatusEnabled, Name: "beta-auto-forbidden", UnlimitedQuota: true, ExpiredTime: -1, Group: "auto"}
	require.NoError(t, keyBetaAutoGroup.InsertForTenant(tenants[2].ID))
	forbiddenAutoCall := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaAutoGroup.Key, `{"model":"gpt-shared","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusForbidden, forbiddenAutoCall.Code)
	keyBetaForbiddenGroup := &model.Token{UserId: caller.Id, Key: "rbetabadg0123456789abcdef0123456789abcdef01", Status: common.TokenStatusEnabled, Name: "beta-bad-group", UnlimitedQuota: true, ExpiredTime: -1, Group: "nonexistent"}
	require.NoError(t, keyBetaForbiddenGroup.InsertForTenant(tenants[2].ID))
	forbiddenGroupCall := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaForbiddenGroup.Key, `{"model":"gpt-shared","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusForbidden, forbiddenGroupCall.Code)

	keyAlphaVip := &model.Token{UserId: caller.Id, Key: "ralphavip0123456789abcdef0123456789abcdef01", Status: common.TokenStatusEnabled, Name: "alpha-vip-key", UnlimitedQuota: true, ExpiredTime: -1, Group: "vip"}
	keyAlphaAuto := &model.Token{UserId: caller.Id, Key: "ralphaaut0123456789abcdef0123456789abcdef01", Status: common.TokenStatusEnabled, Name: "alpha-auto-key", UnlimitedQuota: true, ExpiredTime: -1, Group: "auto", CrossGroupRetry: true}
	keyBetaVip := &model.Token{UserId: caller.Id, Key: "rbetavip00123456789abcdef0123456789abcdef01", Status: common.TokenStatusEnabled, Name: "beta-vip-key", UnlimitedQuota: true, ExpiredTime: -1, Group: "vip"}
	require.NoError(t, keyAlphaVip.InsertForTenant(tenants[1].ID))
	require.NoError(t, keyAlphaAuto.InsertForTenant(tenants[1].ID))
	require.NoError(t, keyBetaVip.InsertForTenant(tenants[2].ID))

	// 2. Same model & same group ("vip"), billed independently per tenant pricing & wallet.
	chatReq := `{"model":"gpt-shared","messages":[{"role":"user","content":"hi"}]}`
	respA := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaVip.Key, chatReq)
	require.Equal(t, http.StatusOK, respA.Code, respA.Body.String())
	assert.Contains(t, respA.Body.String(), "ok-alpha-vip")

	respB := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, chatReq)
	require.Equal(t, http.StatusOK, respB.Code, respB.Body.String())
	assert.Contains(t, respB.Body.String(), "ok-beta")

	// Alpha: ModelRatio=2, CompletionRatio=2, GroupRatio(vip)=2 => (100 + 50*2)*2*2 = 800 quota.
	// Beta:  ModelRatio=5, CompletionRatio=1, GroupRatio(vip)=1 => (100 + 50*1)*5*1 = 750 quota.
	acctA, err := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	require.NoError(t, err)
	acctB, err := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	require.NoError(t, err)
	assert.Equal(t, initQuota-800, acctA.Quota)
	assert.Equal(t, 800, acctA.UsedQuota)
	assert.Equal(t, initQuota-750, acctB.Quota)
	assert.Equal(t, 750, acctB.UsedQuota)

	// Platform User.Quota (default tenant) remains completely untouched.
	defUser, err := model.GetUserById(caller.Id, false)
	require.NoError(t, err)
	assert.Equal(t, initQuota, defUser.Quota)

	// 3. Billing expression per tenant: Alpha charges (100*4+50*8)/1e6*500000*2 = 800; Beta charges fixed($0.5)*1 = 250_000.
	exprReq := `{"model":"expr-shared","messages":[{"role":"user","content":"hi"}]}`
	exprA := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaVip.Key, exprReq)
	require.Equal(t, http.StatusOK, exprA.Code, exprA.Body.String())
	exprB := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, exprReq)
	require.Equal(t, http.StatusOK, exprB.Code, exprB.Body.String())

	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	acctB, _ = model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	assert.Equal(t, initQuota-800-800, acctA.Quota)
	assert.Equal(t, initQuota-750-250_000, acctB.Quota)

	// 4. Exhausting retries on pre-consumed fixed-price request triggers full refund in Beta without affecting Alpha.
	betaFailCount.Store(int64(common.RetryTimes + 1))
	failB := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, exprReq)
	assert.GreaterOrEqual(t, failB.Code, 400)
	require.Eventually(t, func() bool {
		acctBAfterFail, err := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
		return err == nil && acctBAfterFail.Quota == acctB.Quota
	}, 3*time.Second, 20*time.Millisecond)
	acctAAfterFail, err := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	require.NoError(t, err)
	assert.Equal(t, acctA.Quota, acctAAfterFail.Quota)

	// 5. Auto cross-group retry: fail Alpha vip channel, succeed on Alpha default channel, settle using default group ratio (1.0), not initial vip (2.0).
	failingVipSrv := upstreamHandler(&alphaVipHits, nil, true, "never")
	t.Cleanup(failingVipSrv.Close)
	require.NoError(t, model.DB.Model(&model.Channel{}).Where("id = ?", alphaVipCh.Id).Update("base_url", failingVipSrv.URL).Error)
	model.InitChannelCache()

	quotaBeforeRetry := acctA.Quota
	retryRec := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaAuto.Key, chatReq)
	require.Equal(t, http.StatusOK, retryRec.Code, retryRec.Body.String())
	assert.Contains(t, retryRec.Body.String(), "ok-alpha-default")

	// gpt-shared on Alpha: ModelRatio=2, CompletionRatio=2, GroupRatio(default)=1 => (100+50*2)*2*1 = 400 quota (not 800 from vip).
	acctAAfterRetry, _ := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 400, quotaBeforeRetry-acctAAfterRetry.Quota)
	var retryLog model.Log
	require.NoError(t, model.LOG_DB.Where("tenant_id = ? AND type = ?", tenants[1].ID, model.LogTypeConsume).Order("id desc").First(&retryLog).Error)
	assert.Equal(t, "default", retryLog.Group)
	assert.Equal(t, 400, retryLog.Quota)

	// 6. Logs and QuotaData are attributed cleanly per tenant.
	var alphaLogs, betaLogs int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[1].ID, model.LogTypeConsume).Count(&alphaLogs).Error)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[2].ID, model.LogTypeConsume).Count(&betaLogs).Error)
	assert.EqualValues(t, 3, alphaLogs) // gpt-shared, expr-shared, retry-model
	assert.EqualValues(t, 2, betaLogs)  // gpt-shared, expr-shared

	model.SaveQuotaDataCache()
	var qdAlpha, qdBeta []model.QuotaData
	require.NoError(t, model.DB.Where("tenant_id = ?", tenants[1].ID).Find(&qdAlpha).Error)
	require.NoError(t, model.DB.Where("tenant_id = ?", tenants[2].ID).Find(&qdBeta).Error)
	assert.NotEmpty(t, qdAlpha)
	assert.NotEmpty(t, qdBeta)

	// 7. Channel affinity cache isolates same session header between Alpha and Beta.
	*affinityPtr = operation_setting.ChannelAffinitySetting{
		Enabled:           true,
		DefaultTTLSeconds: 600,
		Rules: []operation_setting.ChannelAffinityRule{
			{
				Name:              "session",
				ModelRegex:        []string{"^affinity-model$"},
				IncludeRuleName:   true,
				IncludeModelName:  true,
				IncludeUsingGroup: true,
				KeySources:        []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Affinity-Session"}},
			},
		},
	}
	affA := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaAuto.Key, `{"model":"affinity-model","messages":[{"role":"user","content":"a"}]}`, [2]string{"X-Affinity-Session", "same-session"})
	require.Equal(t, http.StatusOK, affA.Code, affA.Body.String())
	affB := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, `{"model":"affinity-model","messages":[{"role":"user","content":"b"}]}`, [2]string{"X-Affinity-Session", "same-session"})
	require.Equal(t, http.StatusOK, affB.Code, affB.Body.String())
	// Beta must resolve a Beta channel, not Alpha's cached channel ID.
	assert.NotContains(t, affB.Body.String(), "alpha")

	// 8. Model rate limits are isolated per tenant for the same user & model.
	setting.ModelRequestRateLimitEnabled = true
	setting.ModelRequestRateLimitDurationMinutes = 5
	setting.ModelRequestRateLimitCount = 1
	setting.ModelRequestRateLimitSuccessCount = 1

	rlA1 := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaAuto.Key, chatReq)
	require.Equal(t, http.StatusOK, rlA1.Code, rlA1.Body.String())
	rlA2 := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaAuto.Key, chatReq)
	assert.Equal(t, http.StatusTooManyRequests, rlA2.Code)
	// Same user + same model on Beta still succeeds on its first request in the window.
	rlB1 := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, chatReq)
	assert.Equal(t, http.StatusOK, rlB1.Code)

	// 9. Subscription-only relay consumes and refunds the original tenant's subscription.
	setting.ModelRequestRateLimitEnabled = false
	require.NoError(t, model.PurgeSubscriptionPlanCache())
	t.Cleanup(func() { _ = model.PurgeSubscriptionPlanCache() })
	for _, tenant := range tenants[1:] {
		plan := model.SubscriptionPlan{TenantID: tenant.ID, Title: "Shared subscription", Enabled: true, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, TotalAmount: 1_000_000}
		require.NoError(t, model.DB.Create(&plan).Error)
		_, err := model.AdminBindSubscription(caller.Id, plan.Id, "", tenant.ID)
		require.NoError(t, err)
		require.NoError(t, model.UpdateTenantUserBillingPreference(tenant.ID, caller.Id, "subscription_only"))
	}
	beforeA, err := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	require.NoError(t, err)
	beforeB, err := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	require.NoError(t, err)
	subRelay := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyAlphaAuto.Key, chatReq)
	require.Equal(t, http.StatusOK, subRelay.Code, subRelay.Body.String())
	subsA, err := model.GetAllActiveUserSubscriptions(caller.Id, tenants[1].ID)
	require.NoError(t, err)
	require.Len(t, subsA, 1)
	assert.EqualValues(t, 400, subsA[0].Subscription.AmountUsed)
	subsB, err := model.GetAllActiveUserSubscriptions(caller.Id, tenants[2].ID)
	require.NoError(t, err)
	require.Len(t, subsB, 1)
	assert.Zero(t, subsB[0].Subscription.AmountUsed)
	betaFailCount.Store(int64(common.RetryTimes + 1))
	failedSubscription := doJSONRequest(t, engine, http.MethodPost, "/v1/chat/completions", "Bearer sk-"+keyBetaVip.Key, exprReq)
	assert.GreaterOrEqual(t, failedSubscription.Code, 400)
	require.Eventually(t, func() bool {
		var sub model.UserSubscription
		return model.DB.First(&sub, subsB[0].Subscription.Id).Error == nil && sub.AmountUsed == 0
	}, 3*time.Second, 20*time.Millisecond)
	afterA, err := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	require.NoError(t, err)
	afterB, err := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	require.NoError(t, err)
	assert.Equal(t, beforeA.Quota, afterA.Quota)
	assert.Equal(t, beforeB.Quota, afterB.Quota)

}
