package router

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v81"
)

func signStripeWebhookHeader(secret string, payload []byte) string {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + string(payload)))
	return fmt.Sprintf("t=%s,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

func signCreemWebhookHeader(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestTenantPaymentStripeAndCreemEndToEnd(t *testing.T) {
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
		&model.TenantPaymentMerchant{},
		&model.TopUp{},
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
	common.OptionMapRWMutex.RLock()
	origOptionMap := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	model.CaptureTenantOptionDefaults()

	origServerAddr := system_setting.ServerAddress
	origPayMethods := operation_setting.PayMethodsCopy()
	origPaymentSetting := *operation_setting.GetPaymentSetting()
	origTopupGroupRatio := common.TopupGroupRatio2JSONString()
	origQuotaPerUnit := common.QuotaPerUnit

	origStripeAPISecret := setting.StripeApiSecret
	origStripeWebhookSecret := setting.StripeWebhookSecret
	origStripePriceID := setting.StripePriceId
	origStripeUnitPrice := setting.StripeUnitPrice
	origStripeMinTopUp := setting.StripeMinTopUp
	origStripePromo := setting.StripePromotionCodesEnabled

	origCreemAPIKey := setting.CreemApiKey
	origCreemProducts := setting.CreemProducts
	origCreemTestMode := setting.CreemTestMode
	origCreemWebhookSecret := setting.CreemWebhookSecret

	common.QuotaPerUnit = 500_000
	system_setting.ServerAddress = "https://site.example.com"
	t.Cleanup(func() {
		system_setting.ServerAddress = origServerAddr
		operation_setting.PayMethods = origPayMethods
		*operation_setting.GetPaymentSetting() = origPaymentSetting
		_ = common.UpdateTopupGroupRatioByJSONString(origTopupGroupRatio)
		common.QuotaPerUnit = origQuotaPerUnit

		setting.StripeApiSecret = origStripeAPISecret
		setting.StripeWebhookSecret = origStripeWebhookSecret
		setting.StripePriceId = origStripePriceID
		setting.StripeUnitPrice = origStripeUnitPrice
		setting.StripeMinTopUp = origStripeMinTopUp
		setting.StripePromotionCodesEnabled = origStripePromo

		setting.CreemApiKey = origCreemAPIKey
		setting.CreemProducts = origCreemProducts
		setting.CreemTestMode = origCreemTestMode
		setting.CreemWebhookSecret = origCreemWebhookSecret

		common.OptionMapRWMutex.Lock()
		common.OptionMap = origOptionMap
		common.OptionMapRWMutex.Unlock()
		model.CaptureTenantOptionDefaults()
	})

	tenants := []model.Tenant{
		{Slug: "default", Name: "Default", Status: common.UserStatusEnabled},
		{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled},
		{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled},
	}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
	}

	platformRoot := &model.User{Username: "sc-plat-root", AffCode: "scpr1", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", Quota: 100_000, AuthVersion: 1}
	alphaRoot := &model.User{Username: "sc-alpha-root", AffCode: "scar1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	betaRoot := &model.User{Username: "sc-beta-root", AffCode: "scbr1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	caller := &model.User{Username: "sc-caller", AffCode: "scc1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", Quota: 100_000, AuthVersion: 1}
	for _, u := range []*model.User{platformRoot, alphaRoot, betaRoot, caller} {
		require.NoError(t, model.DB.Create(u).Error)
	}
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[0].ID, UserID: platformRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: alphaRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: betaRoot.Id, Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[0].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[1].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "vip", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, model.DB.Create(&model.TenantMembership{TenantID: tenants[2].ID, UserID: caller.Id, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}).Error)

	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[1].ID, UserID: caller.Id, Quota: 100_000}).Error)
	require.NoError(t, model.DB.Create(&model.TenantUserAccount{TenantID: tenants[2].ID, UserID: caller.Id, Quota: 100_000}).Error)

	for k, v := range map[string]string{
		"payment_setting.compliance_confirmed":     "true",
		"payment_setting.compliance_terms_version": operation_setting.CurrentComplianceTermsVersion,
	} {
		require.NoError(t, model.UpdateOption(k, v))
	}

	engine := gin.New()
	SetApiRouter(engine)

	platformAuth := authBearerForUser(t, platformRoot.Id)
	alphaAuth := authBearerForUser(t, alphaRoot.Id)
	betaAuth := authBearerForUser(t, betaRoot.Id)
	callerAuth := authBearerForUser(t, caller.Id)

	putOpt := func(auth, tenantSlug, key, val string) *httptest.ResponseRecorder {
		body, err := common.Marshal(map[string]string{"key": key, "value": val})
		require.NoError(t, err)
		target := "/api/option/"
		if tenantSlug != "" {
			target += "?tenant=" + tenantSlug
		}
		return doJSONRequest(t, engine, http.MethodPut, target, auth, string(body))
	}

	// Default tenant Stripe + Creem settings
	for _, kv := range [][2]string{
		{"StripeApiSecret", "sk_test_default_1"},
		{"StripeWebhookSecret", "whsec_def_1"},
		{"StripePriceId", "price_def_1"},
		{"StripeUnitPrice", "7.3"},
		{"StripeMinTopUp", "1"},
		{"StripePromotionCodesEnabled", "false"},
		{"CreemApiKey", "ck_def_1"},
		{"CreemWebhookSecret", "cwh_def_1"},
		{"CreemTestMode", "false"},
		{"CreemProducts", `[{"productId":"prod_def_1","name":"DefPack","price":5,"currency":"USD","quota":500000}]`},
	} {
		rec := putOpt(platformAuth, "", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// Alpha tenant Stripe + Creem settings with vip topup group ratio = 2
	for _, kv := range [][2]string{
		{"TopupGroupRatio", `{"default":1,"vip":2}`},
		{"StripeApiSecret", "sk_test_alpha_1"},
		{"StripeWebhookSecret", "whsec_alpha_1"},
		{"StripePriceId", "price_alpha_1"},
		{"StripeUnitPrice", "10"},
		{"StripeMinTopUp", "5"},
		{"StripePromotionCodesEnabled", "true"},
		{"CreemApiKey", "ck_alpha_1"},
		{"CreemWebhookSecret", "cwh_alpha_1"},
		{"CreemTestMode", "true"},
		{"CreemProducts", `[{"productId":"prod_alpha_1","name":"AlphaPack","price":12,"currency":"USD","quota":1500000}]`},
	} {
		rec := putOpt(alphaAuth, "alpha", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// Beta tenant Stripe + Creem settings
	for _, kv := range [][2]string{
		{"StripeApiSecret", "sk_test_beta_1"},
		{"StripeWebhookSecret", "whsec_beta_1"},
		{"StripePriceId", "price_beta_1"},
		{"StripeUnitPrice", "9"},
		{"StripeMinTopUp", "2"},
		{"CreemApiKey", "ck_beta_1"},
		{"CreemWebhookSecret", "cwh_beta_1"},
		{"CreemTestMode", "false"},
		{"CreemProducts", `[{"productId":"prod_beta_1","name":"BetaPack","price":20,"currency":"USD","quota":2000000}]`},
	} {
		rec := putOpt(betaAuth, "beta", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// 1) Option isolation + secret redaction + TopUpInfo isolation
	alphaOpts := doJSONRequest(t, engine, http.MethodGet, "/api/option/?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, alphaOpts.Code)
	alphaOptsBody := alphaOpts.Body.String()
	assert.Contains(t, alphaOptsBody, "price_alpha_1")
	assert.Contains(t, alphaOptsBody, "prod_alpha_1")
	assert.NotContains(t, alphaOptsBody, "price_beta_1")
	assert.NotContains(t, alphaOptsBody, "prod_beta_1")
	assert.NotContains(t, alphaOptsBody, "sk_test_alpha_1")
	assert.NotContains(t, alphaOptsBody, "whsec_alpha_1")
	assert.NotContains(t, alphaOptsBody, "ck_alpha_1")
	assert.NotContains(t, alphaOptsBody, "cwh_alpha_1")

	alphaInfo := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup/info?tenant=alpha", callerAuth, "")
	require.Equal(t, http.StatusOK, alphaInfo.Code)
	var alphaInfoParsed struct {
		Success bool `json:"success"`
		Data    struct {
			EnableStripeTopup bool            `json:"enable_stripe_topup"`
			EnableCreemTopup  bool            `json:"enable_creem_topup"`
			StripeMinTopup    int             `json:"stripe_min_topup"`
			CreemProducts     json.RawMessage `json:"creem_products"`
			PayMethods        []struct {
				Type string `json:"type"`
			} `json:"pay_methods"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(alphaInfo.Body.Bytes(), &alphaInfoParsed))
	assert.True(t, alphaInfoParsed.Success)
	assert.True(t, alphaInfoParsed.Data.EnableStripeTopup)
	assert.True(t, alphaInfoParsed.Data.EnableCreemTopup)
	assert.Equal(t, 5, alphaInfoParsed.Data.StripeMinTopup)
	assert.Contains(t, string(alphaInfoParsed.Data.CreemProducts), "prod_alpha_1")
	assert.NotContains(t, string(alphaInfoParsed.Data.CreemProducts), "prod_beta_1")
	hasStripeMethod := false
	for _, m := range alphaInfoParsed.Data.PayMethods {
		if m.Type == model.PaymentMethodStripe {
			hasStripeMethod = true
		}
	}
	assert.True(t, hasStripeMethod)

	betaInfo := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup/info?tenant=beta", callerAuth, "")
	require.Equal(t, http.StatusOK, betaInfo.Code)
	assert.Contains(t, betaInfo.Body.String(), "prod_beta_1")
	assert.NotContains(t, betaInfo.Body.String(), "prod_alpha_1")

	// 2) Stripe quote + checkout creation with per-tenant client config
	type capturedStripeCall struct {
		apiSecret string
		params    *stripe.CheckoutSessionParams
	}
	var stripeCalls []capturedStripeCall
	restoreStripeCreator := controller.SetStripeSessionCreatorForTest(func(apiSecret string, params *stripe.CheckoutSessionParams) (string, error) {
		stripeCalls = append(stripeCalls, capturedStripeCall{apiSecret: apiSecret, params: params})
		return "https://checkout.stripe.mock/" + stripe.StringValue(params.ClientReferenceID), nil
	})
	t.Cleanup(restoreStripeCreator)

	// Alpha quote: 5 * 10 * 2 (vip) = 100.00
	alphaAmountRec := doJSONRequest(t, engine, http.MethodPost, "/api/user/stripe/amount?tenant=alpha", callerAuth, `{"amount":5,"payment_method":"stripe"}`)
	require.Equal(t, http.StatusOK, alphaAmountRec.Code)
	assert.Contains(t, alphaAmountRec.Body.String(), `"data":"100.00"`)

	// Alpha min top-up is 5; amount=2 is rejected, while Beta allows amount=2.
	alphaMinReject := doJSONRequest(t, engine, http.MethodPost, "/api/user/stripe/pay?tenant=alpha", callerAuth, `{"amount":2,"payment_method":"stripe"}`)
	require.Equal(t, http.StatusOK, alphaMinReject.Code)
	assert.Contains(t, alphaMinReject.Body.String(), `"success":false`)

	createStripeOrder := func(tenantSlug string, amount int64) (capturedStripeCall, model.TopUp, model.TenantPaymentMerchant) {
		prevLen := len(stripeCalls)
		target := "/api/user/stripe/pay"
		if tenantSlug != "" {
			target += "?tenant=" + tenantSlug
		}
		rec := doJSONRequest(t, engine, http.MethodPost, target, callerAuth, fmt.Sprintf(`{"amount":%d,"payment_method":"stripe"}`, amount))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "checkout.stripe.mock")
		require.Len(t, stripeCalls, prevLen+1)
		call := stripeCalls[prevLen]
		refID := stripe.StringValue(call.params.ClientReferenceID)
		require.NotEmpty(t, refID)
		topUp := model.GetTopUpByTradeNo(refID)
		require.NotNil(t, topUp)
		merchant, err := model.GetTenantPaymentMerchantByID(topUp.PaymentMerchantID)
		require.NoError(t, err)
		return call, *topUp, *merchant
	}

	callA1, orderA1, merchantStripeA1 := createStripeOrder("alpha", 6)
	assert.Equal(t, "sk_test_alpha_1", callA1.apiSecret)
	assert.Equal(t, "price_alpha_1", stripe.StringValue(callA1.params.LineItems[0].Price))
	assert.True(t, stripe.BoolValue(callA1.params.AllowPromotionCodes))
	assert.Contains(t, stripe.StringValue(callA1.params.SuccessURL), "tenant=alpha")
	assert.Contains(t, stripe.StringValue(callA1.params.CancelURL), "tenant=alpha")
	assert.Nil(t, callA1.params.Customer)
	assert.Equal(t, tenants[1].ID, orderA1.TenantID)

	callB1, orderB1, merchantStripeB1 := createStripeOrder("beta", 2)
	assert.Equal(t, "sk_test_beta_1", callB1.apiSecret)
	assert.Equal(t, tenants[2].ID, orderB1.TenantID)

	callD1, orderD1, merchantStripeD1 := createStripeOrder("", 3)
	assert.Equal(t, "sk_test_default_1", callD1.apiSecret)
	assert.Equal(t, tenants[0].ID, orderD1.TenantID)

	// Keep another pending Alpha order before rotating Alpha Stripe keys.
	_, orderA_preRotate, merchantStripeA_pre := createStripeOrder("alpha", 5)
	assert.Equal(t, merchantStripeA1.ID, merchantStripeA_pre.ID)

	buildStripeEventPayload := func(tradeNo, customerID string, amountTotal int64) []byte {
		payloadMap := map[string]any{
			"id":          "evt_" + tradeNo,
			"object":      "event",
			"type":        "checkout.session.completed",
			"api_version": "2024-12-18.acacia",
			"data": map[string]any{
				"object": map[string]any{
					"object":              "checkout.session",
					"client_reference_id": tradeNo,
					"customer":            customerID,
					"status":              "complete",
					"payment_status":      "paid",
					"amount_total":        amountTotal,
					"currency":            "usd",
				},
			},
		}
		raw, err := common.Marshal(payloadMap)
		require.NoError(t, err)
		return raw
	}

	callStripeWebhook := func(path, secret string, payload []byte) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Stripe-Signature", signStripeWebhookHeader(secret, payload))
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	// Cross-merchant & legacy rejection for Alpha Stripe order
	alphaPayload := buildStripeEventPayload(orderA1.TradeNo, "cus_alpha_1", 12000)
	assert.Equal(t, http.StatusForbidden, callStripeWebhook("/api/payment/callback/"+merchantStripeB1.CallbackRef+"/stripe_webhook", "whsec_beta_1", alphaPayload))
	assert.Equal(t, http.StatusForbidden, callStripeWebhook("/api/stripe/webhook", "whsec_def_1", alphaPayload))

	// Valid Alpha Stripe callback credits Alpha wallet without mutating global caller.StripeCustomer or caller.Quota
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/payment/callback/"+merchantStripeA1.CallbackRef+"/stripe_webhook", "whsec_alpha_1", alphaPayload))
	acctA, err := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	require.NoError(t, err)
	assert.Equal(t, 100_000+12*500_000, acctA.Quota)
	defUser, err := model.GetUserById(caller.Id, false)
	require.NoError(t, err)
	assert.Equal(t, 100_000, defUser.Quota)
	assert.Empty(t, defUser.StripeCustomer)

	// Replay is idempotent (200, no duplicate credit)
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/payment/callback/"+merchantStripeA1.CallbackRef+"/stripe_webhook", "whsec_alpha_1", alphaPayload))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+12*500_000, acctA.Quota)

	// Cross-tenant replay on completed order still returns 403
	assert.Equal(t, http.StatusForbidden, callStripeWebhook("/api/payment/callback/"+merchantStripeB1.CallbackRef+"/stripe_webhook", "whsec_beta_1", alphaPayload))

	// Rotate Alpha Stripe secret while orderA_preRotate is pending
	recRotateStripe := putOpt(alphaAuth, "alpha", "StripeWebhookSecret", "whsec_alpha_2")
	require.Equal(t, http.StatusOK, recRotateStripe.Code)
	recRotateStripeKey := putOpt(alphaAuth, "alpha", "StripeApiSecret", "sk_test_alpha_2")
	require.Equal(t, http.StatusOK, recRotateStripeKey.Code)

	_, orderA_postRotate, merchantStripeA2 := createStripeOrder("alpha", 5)
	assert.NotEqual(t, merchantStripeA1.ID, merchantStripeA2.ID)
	assert.NotEqual(t, orderA_postRotate.TradeNo, orderA_preRotate.TradeNo)

	preRotateStripePayload := buildStripeEventPayload(orderA_preRotate.TradeNo, "cus_alpha_old", 10000)
	assert.Equal(t, http.StatusForbidden, callStripeWebhook("/api/payment/callback/"+merchantStripeA2.CallbackRef+"/stripe_webhook", "whsec_alpha_2", preRotateStripePayload))
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/payment/callback/"+merchantStripeA1.CallbackRef+"/stripe_webhook", "whsec_alpha_1", preRotateStripePayload))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+22*500_000, acctA.Quota)

	// Default tenant legacy Stripe order (tenant_id=0, payment_merchant_id=0) + default rotation fallback
	legacyStripeDBOrder := &model.TopUp{
		UserId:          caller.Id,
		Amount:          2,
		Money:           2.0,
		TradeNo:         "LEGACY_STRIPE_DEFAULT_1",
		PaymentMethod:   model.PaymentMethodStripe,
		PaymentProvider: model.PaymentProviderStripe,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	require.NoError(t, legacyStripeDBOrder.Insert())
	legacyStripePayload := buildStripeEventPayload(legacyStripeDBOrder.TradeNo, "cus_def_legacy", 1460)
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/stripe/webhook", "whsec_def_1", legacyStripePayload))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+2*500_000, defUser.Quota)
	assert.Equal(t, "cus_def_legacy", defUser.StripeCustomer)

	// Rotate default Stripe secret while orderD1 (bound to merchantStripeD1) is still pending
	require.Equal(t, http.StatusOK, putOpt(platformAuth, "", "StripeWebhookSecret", "whsec_def_2").Code)
	orderD1Payload := buildStripeEventPayload(orderD1.TradeNo, "cus_def_1", 2190)
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/stripe/webhook", "whsec_def_1", orderD1Payload))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+5*500_000, defUser.Quota)
	assert.Equal(t, merchantStripeD1.ID, orderD1.PaymentMerchantID)

	// Settle Beta Stripe order on Beta callback as well
	betaPayload := buildStripeEventPayload(orderB1.TradeNo, "cus_beta_1", 1800)
	assert.Equal(t, http.StatusOK, callStripeWebhook("/api/payment/callback/"+merchantStripeB1.CallbackRef+"/stripe_webhook", "whsec_beta_1", betaPayload))
	acctB, _ := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	assert.Equal(t, 100_000+2*500_000, acctB.Quota)

	// 3) Creem checkout creation + callback isolation + rotation + legacy fallback
	type capturedCreemCall struct {
		apiKey   string
		testMode bool
		refID    string
		product  string
	}
	var creemCalls []capturedCreemCall
	restoreCreemCreator := controller.SetCreemCheckoutCreatorForTest(func(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *controller.CreemProduct, email string, username string) (string, error) {
		creemCalls = append(creemCalls, capturedCreemCall{
			apiKey:   cfg.ApiKey,
			testMode: cfg.TestMode,
			refID:    referenceId,
			product:  product.ProductId,
		})
		return "https://checkout.creem.mock/" + referenceId, nil
	})
	t.Cleanup(restoreCreemCreator)

	// Alpha rejects Beta's product ID
	alphaWrongProd := doJSONRequest(t, engine, http.MethodPost, "/api/user/creem/pay?tenant=alpha", callerAuth, `{"product_id":"prod_beta_1","payment_method":"creem"}`)
	require.Equal(t, http.StatusOK, alphaWrongProd.Code)
	assert.Contains(t, alphaWrongProd.Body.String(), `"message":"error"`)
	assert.Contains(t, alphaWrongProd.Body.String(), "Product does not exist")

	createCreemOrder := func(tenantSlug, productID string) (capturedCreemCall, model.TopUp, model.TenantPaymentMerchant) {
		prevLen := len(creemCalls)
		target := "/api/user/creem/pay"
		if tenantSlug != "" {
			target += "?tenant=" + tenantSlug
		}
		rec := doJSONRequest(t, engine, http.MethodPost, target, callerAuth, fmt.Sprintf(`{"product_id":%q,"payment_method":"creem"}`, productID))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "checkout.creem.mock")
		require.Len(t, creemCalls, prevLen+1)
		call := creemCalls[prevLen]
		topUp := model.GetTopUpByTradeNo(call.refID)
		require.NotNil(t, topUp)
		merchant, err := model.GetTenantPaymentMerchantByID(topUp.PaymentMerchantID)
		require.NoError(t, err)
		return call, *topUp, *merchant
	}

	creemCallA1, creemOrderA1, merchantCreemA1 := createCreemOrder("alpha", "prod_alpha_1")
	assert.Equal(t, "ck_alpha_1", creemCallA1.apiKey)
	assert.True(t, creemCallA1.testMode)
	assert.Equal(t, tenants[1].ID, creemOrderA1.TenantID)

	_, creemOrderA_pre, merchantCreemA_pre := createCreemOrder("alpha", "prod_alpha_1")
	assert.Equal(t, merchantCreemA1.ID, merchantCreemA_pre.ID)

	creemCallB1, creemOrderB1, merchantCreemB1 := createCreemOrder("beta", "prod_beta_1")
	assert.Equal(t, "ck_beta_1", creemCallB1.apiKey)
	assert.False(t, creemCallB1.testMode)
	assert.Equal(t, tenants[2].ID, creemOrderB1.TenantID)

	creemCallD1, creemOrderD1, merchantCreemD1 := createCreemOrder("", "prod_def_1")
	assert.Equal(t, "ck_def_1", creemCallD1.apiKey)
	assert.False(t, creemCallD1.testMode)
	assert.Equal(t, tenants[0].ID, creemOrderD1.TenantID)

	buildCreemPayload := func(tradeNo, email string) []byte {
		payloadMap := map[string]any{
			"id":         "evt_creem_" + tradeNo,
			"eventType":  "checkout.completed",
			"created_at": time.Now().Unix(),
			"object": map[string]any{
				"id":         "chk_" + tradeNo,
				"object":     "checkout",
				"request_id": tradeNo,
				"order": map[string]any{
					"id":          "ord_" + tradeNo,
					"status":      "paid",
					"type":        "onetime",
					"amount_paid": 1200,
					"currency":    "USD",
				},
				"product": map[string]any{
					"name": "AlphaPack",
				},
				"customer": map[string]any{
					"email": email,
					"name":  "Buyer",
				},
			},
		}
		raw, err := common.Marshal(payloadMap)
		require.NoError(t, err)
		return raw
	}

	callCreemWebhook := func(path, secret string, payload []byte) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(controller.CreemSignatureHeader, signCreemWebhookHeader(secret, payload))
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	alphaCreemPayload := buildCreemPayload(creemOrderA1.TradeNo, "alpha-buyer@example.com")
	assert.Equal(t, http.StatusForbidden, callCreemWebhook("/api/payment/callback/"+merchantCreemB1.CallbackRef+"/creem_webhook", "cwh_beta_1", alphaCreemPayload))
	assert.Equal(t, http.StatusForbidden, callCreemWebhook("/api/creem/webhook", "cwh_def_1", alphaCreemPayload))

	// Valid Alpha Creem callback credits Alpha wallet (+1_500_000) without filling global caller email
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/payment/callback/"+merchantCreemA1.CallbackRef+"/creem_webhook", "cwh_alpha_1", alphaCreemPayload))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+22*500_000+1_500_000, acctA.Quota)
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Empty(t, defUser.Email)

	// Replay is idempotent
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/payment/callback/"+merchantCreemA1.CallbackRef+"/creem_webhook", "cwh_alpha_1", alphaCreemPayload))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+22*500_000+1_500_000, acctA.Quota)

	// Completed order replayed to wrong merchant is still 403
	assert.Equal(t, http.StatusForbidden, callCreemWebhook("/api/payment/callback/"+merchantCreemB1.CallbackRef+"/creem_webhook", "cwh_beta_1", alphaCreemPayload))

	// Rotate Alpha Creem secret while creemOrderA_pre is pending
	require.Equal(t, http.StatusOK, putOpt(alphaAuth, "alpha", "CreemWebhookSecret", "cwh_alpha_2").Code)
	require.Equal(t, http.StatusOK, putOpt(alphaAuth, "alpha", "CreemApiKey", "ck_alpha_2").Code)
	_, creemOrderA_post, merchantCreemA2 := createCreemOrder("alpha", "prod_alpha_1")
	assert.NotEqual(t, merchantCreemA1.ID, merchantCreemA2.ID)
	assert.NotEqual(t, creemOrderA_post.TradeNo, creemOrderA_pre.TradeNo)

	preCreemPayload := buildCreemPayload(creemOrderA_pre.TradeNo, "alpha-old@example.com")
	assert.Equal(t, http.StatusForbidden, callCreemWebhook("/api/payment/callback/"+merchantCreemA2.CallbackRef+"/creem_webhook", "cwh_alpha_2", preCreemPayload))
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/payment/callback/"+merchantCreemA1.CallbackRef+"/creem_webhook", "cwh_alpha_1", preCreemPayload))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+22*500_000+3_000_000, acctA.Quota)

	// Default tenant legacy Creem order (tenant_id=0, payment_merchant_id=0) + default rotation fallback
	legacyCreemDBOrder := &model.TopUp{
		UserId:          caller.Id,
		Amount:          500_000,
		Money:           5.00,
		TradeNo:         "LEGACY_CREEM_DEFAULT_1",
		PaymentMethod:   model.PaymentMethodCreem,
		PaymentProvider: model.PaymentProviderCreem,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	require.NoError(t, legacyCreemDBOrder.Insert())
	legacyCreemPayload := buildCreemPayload(legacyCreemDBOrder.TradeNo, "def-creem@example.com")
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/creem/webhook", "cwh_def_1", legacyCreemPayload))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+6*500_000, defUser.Quota)
	assert.Equal(t, "def-creem@example.com", defUser.Email)

	require.Equal(t, http.StatusOK, putOpt(platformAuth, "", "CreemWebhookSecret", "cwh_def_2").Code)
	creemOrderD1Payload := buildCreemPayload(creemOrderD1.TradeNo, "")
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/creem/webhook", "cwh_def_1", creemOrderD1Payload))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+7*500_000, defUser.Quota)
	assert.Equal(t, merchantCreemD1.ID, creemOrderD1.PaymentMerchantID)

	// Verify Beta Creem order settles cleanly into Beta wallet only
	betaCreemPayload := buildCreemPayload(creemOrderB1.TradeNo, "")
	assert.Equal(t, http.StatusOK, callCreemWebhook("/api/payment/callback/"+merchantCreemB1.CallbackRef+"/creem_webhook", "cwh_beta_1", betaCreemPayload))
	acctB, _ = model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	assert.Equal(t, 100_000+2*500_000+2_000_000, acctB.Quota)

	// Top-up log isolation check
	var alphaTopUpLogCount, betaTopUpLogCount int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[1].ID, model.LogTypeTopup).Count(&alphaTopUpLogCount).Error)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[2].ID, model.LogTypeTopup).Count(&betaTopUpLogCount).Error)
	assert.EqualValues(t, 4, alphaTopUpLogCount)
	assert.EqualValues(t, 2, betaTopUpLogCount)
}
