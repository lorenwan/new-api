package controller

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type subscriptionPaymentTestEnv struct {
	db            *gorm.DB
	defaultTenant model.Tenant
	alphaTenant   model.Tenant
	betaTenant    model.Tenant
	user          model.User
	defaultPlan   model.SubscriptionPlan
	alphaPlan     model.SubscriptionPlan
	betaPlan      model.SubscriptionPlan
}

func setupSubscriptionPaymentTenantTestEnv(t *testing.T) *subscriptionPaymentTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)

	dsn := fmt.Sprintf("file:%s_%d?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Tenant{},
		&model.TenantOption{},
		&model.TenantMembership{},
		&model.TenantUserAccount{},
		&model.TenantPaymentMerchant{},
		&model.Option{},
		&model.User{},
		&model.TopUp{},
		&model.SubscriptionPlan{},
		&model.SubscriptionOrder{},
		&model.UserSubscription{},
		&model.Log{},
	))

	oldDB := model.DB
	model.DB = db
	t.Cleanup(func() { model.DB = oldDB })

	oldLogDB := model.LOG_DB
	model.LOG_DB = db
	t.Cleanup(func() { model.LOG_DB = oldLogDB })

	oldRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = oldRedis })

	common.OptionMapRWMutex.Lock()
	oldOptionMap := make(map[string]string, len(common.OptionMap))
	for k, v := range common.OptionMap {
		oldOptionMap[k] = v
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = oldOptionMap
		common.OptionMapRWMutex.Unlock()
		model.CaptureTenantOptionDefaults()
	})

	oldServerAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://example.com"
	t.Cleanup(func() { system_setting.ServerAddress = oldServerAddress })

	oldCompliance := operation_setting.GetPaymentSetting().ComplianceConfirmed
	oldComplianceVersion := operation_setting.GetPaymentSetting().ComplianceTermsVersion
	operation_setting.GetPaymentSetting().ComplianceConfirmed = true
	operation_setting.GetPaymentSetting().ComplianceTermsVersion = operation_setting.CurrentComplianceTermsVersion
	t.Cleanup(func() {
		operation_setting.GetPaymentSetting().ComplianceConfirmed = oldCompliance
		operation_setting.GetPaymentSetting().ComplianceTermsVersion = oldComplianceVersion
	})

	defaultTenant := model.Tenant{Slug: "default", Name: "Default", Status: common.UserStatusEnabled}
	alphaTenant := model.Tenant{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled}
	betaTenant := model.Tenant{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled}
	require.NoError(t, db.Create(&defaultTenant).Error)
	require.NoError(t, db.Create(&alphaTenant).Error)
	require.NoError(t, db.Create(&betaTenant).Error)

	user := model.User{
		Username: "subbuyer",
		Email:    "subbuyer@example.com",
		Role:     common.RoleCommonUser,
		Status:   common.UserStatusEnabled,
		Group:    "default",
		Quota:    10000,
	}
	require.NoError(t, db.Create(&user).Error)
	require.NoError(t, db.Create(&model.TenantMembership{
		TenantID: defaultTenant.ID,
		UserID:   user.Id,
		Role:     common.RoleCommonUser,
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&model.TenantMembership{
		TenantID: alphaTenant.ID,
		UserID:   user.Id,
		Role:     common.RoleCommonUser,
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)
	require.NoError(t, db.Create(&model.TenantMembership{
		TenantID: betaTenant.ID,
		UserID:   user.Id,
		Role:     common.RoleCommonUser,
		Group:    "default",
		Status:   common.UserStatusEnabled,
	}).Error)

	defaultPlan := model.SubscriptionPlan{
		TenantID:              defaultTenant.ID,
		Title:                 "Default Pro",
		PriceAmount:           19.90,
		TotalAmount:           100000,
		DurationUnit:          model.SubscriptionDurationMonth,
		DurationValue:         1,
		QuotaResetPeriod:      model.SubscriptionResetNever,
		Enabled:               true,
		StripePriceId:         "price_default_1",
		CreemProductId:        "prod_creem_default_1",
		WaffoPancakeProductId: "PROD_DEFAULT_1",
	}
	alphaPlan := model.SubscriptionPlan{
		TenantID:              alphaTenant.ID,
		Title:                 "Alpha Pro",
		PriceAmount:           29.90,
		TotalAmount:           200000,
		DurationUnit:          model.SubscriptionDurationMonth,
		DurationValue:         1,
		QuotaResetPeriod:      model.SubscriptionResetNever,
		Enabled:               true,
		StripePriceId:         "price_alpha_1",
		CreemProductId:        "prod_creem_alpha_1",
		WaffoPancakeProductId: "PROD_ALPHA_1",
	}
	betaPlan := model.SubscriptionPlan{
		TenantID:              betaTenant.ID,
		Title:                 "Beta Pro",
		PriceAmount:           39.90,
		TotalAmount:           300000,
		DurationUnit:          model.SubscriptionDurationMonth,
		DurationValue:         1,
		QuotaResetPeriod:      model.SubscriptionResetNever,
		Enabled:               true,
		StripePriceId:         "price_beta_1",
		CreemProductId:        "prod_creem_beta_1",
		WaffoPancakeProductId: "PROD_BETA_1",
	}
	require.NoError(t, db.Create(&defaultPlan).Error)
	require.NoError(t, db.Create(&alphaPlan).Error)
	require.NoError(t, db.Create(&betaPlan).Error)

	return &subscriptionPaymentTestEnv{
		db:            db,
		defaultTenant: defaultTenant,
		alphaTenant:   alphaTenant,
		betaTenant:    betaTenant,
		user:          user,
		defaultPlan:   defaultPlan,
		alphaPlan:     alphaPlan,
		betaPlan:      betaPlan,
	}
}

func setTenantOptionKV(t *testing.T, db *gorm.DB, tenantID int, key, value string) {
	t.Helper()
	require.NoError(t, db.Create(&model.TenantOption{
		TenantID: tenantID,
		Key:      key,
		Value:    value,
	}).Error)
}

func signStripeTestPayload(payload []byte, secret string, ts int64) string {
	signedPayload := fmt.Sprintf("%d.%s", ts, string(payload))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signedPayload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("t=%d,v1=%s", ts, sig)
}

func countUserSubscriptionsForTenant(t *testing.T, db *gorm.DB, tenantID, userID, planID int) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Model(&model.UserSubscription{}).
		Where("tenant_id = ? AND user_id = ? AND plan_id = ?", tenantID, userID, planID).
		Count(&count).Error)
	return count
}

func TestTenantMiddlewareAllowsSubscriptionOnlinePayments(t *testing.T) {
	env := setupSubscriptionPaymentTenantTestEnv(t)
	router := gin.New()
	router.Use(middleware.RejectUnmigratedTenantRoutes())

	okHandler := func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
	router.POST("/api/subscription/epay/pay", okHandler)
	router.POST("/api/subscription/stripe/pay", okHandler)
	router.POST("/api/subscription/creem/pay", okHandler)
	router.POST("/api/subscription/waffo-pancake/pay", okHandler)
	router.POST("/api/option/waffo-pancake/subscription-product", okHandler)
	router.GET("/api/option/waffo-pancake/subscription-product-options", okHandler)

	endpoints := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/subscription/epay/pay?tenant=" + env.alphaTenant.Slug},
		{http.MethodPost, "/api/subscription/stripe/pay?tenant=" + env.alphaTenant.Slug},
		{http.MethodPost, "/api/subscription/creem/pay?tenant=" + env.alphaTenant.Slug},
		{http.MethodPost, "/api/subscription/waffo-pancake/pay?tenant=" + env.alphaTenant.Slug},
		{http.MethodPost, "/api/option/waffo-pancake/subscription-product?tenant=" + env.alphaTenant.Slug},
		{http.MethodGet, "/api/option/waffo-pancake/subscription-product-options?tenant=" + env.alphaTenant.Slug},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code, "expected %s %s to pass RejectUnmigratedTenantRoutes", ep.method, ep.path)
	}
}

func TestTenantSubscriptionEpayFlowAndIsolation(t *testing.T) {
	env := setupSubscriptionPaymentTenantTestEnv(t)

	// Configure distinct EPay merchants for alpha and beta, plus legacy default global config.
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "PayAddress", "https://epay-alpha.example.com")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "EpayId", "1001")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "EpayKey", "alpha-epay-secret")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "PayMethods", `[{"name":"Alipay","type":"alipay"}]`)
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "ServerAddress", "https://example.com")

	setTenantOptionKV(t, env.db, env.betaTenant.ID, "PayAddress", "https://epay-beta.example.com")
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "EpayId", "2002")
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "EpayKey", "beta-epay-secret")
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "PayMethods", `[{"name":"Alipay","type":"alipay"}]`)
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "ServerAddress", "https://example.com")

	oldPayAddress := operation_setting.PayAddress
	oldEpayId := operation_setting.EpayId
	oldEpayKey := operation_setting.EpayKey
	oldPayMethods := operation_setting.PayMethods
	operation_setting.PayAddress = "https://epay-default.example.com"
	operation_setting.EpayId = "9009"
	operation_setting.EpayKey = "default-epay-secret"
	operation_setting.PayMethods = []map[string]string{{"name": "Alipay", "type": "alipay"}}
	t.Cleanup(func() {
		operation_setting.PayAddress = oldPayAddress
		operation_setting.EpayId = oldEpayId
		operation_setting.EpayKey = oldEpayKey
		operation_setting.PayMethods = oldPayMethods
	})

	betaMerchant, err := model.EnsureActiveTenantPaymentMerchant(
		env.betaTenant.ID,
		model.PaymentProviderEpay,
		model.MerchantEnvLive,
		`{"pay_address":"https://epay-beta.example.com","epay_id":"2002","epay_key":"beta-epay-secret"}`,
	)
	require.NoError(t, err)

	router := gin.New()
	router.POST("/api/subscription/epay/pay", func(c *gin.Context) {
		c.Set("id", env.user.Id)
		switch c.Query("tenant") {
		case env.alphaTenant.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleCommonUser})
		case env.betaTenant.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: env.betaTenant, Role: common.RoleCommonUser})
		}
		SubscriptionRequestEpay(c)
	})
	router.POST("/api/payment/callback/:merchant_ref/:operation", TenantPaymentCallback)
	router.POST("/api/subscription/epay/notify", SubscriptionEpayNotify)
	router.GET("/api/subscription/epay/return", SubscriptionEpayReturn)

	// 1. Cross-tenant plan purchase is rejected (alpha cannot buy beta's plan).
	crossReq := httptest.NewRequest(http.MethodPost, "/api/subscription/epay/pay?tenant=alpha",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%d,"payment_method":"alipay"}`, env.betaPlan.Id)))
	crossRec := httptest.NewRecorder()
	router.ServeHTTP(crossRec, crossReq)
	assert.Contains(t, crossRec.Body.String(), `"success":false`)

	// 2. Alpha tenant creates subscription order.
	alphaReq := httptest.NewRequest(http.MethodPost, "/api/subscription/epay/pay?tenant=alpha",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%d,"payment_method":"alipay"}`, env.alphaPlan.Id)))
	alphaRec := httptest.NewRecorder()
	router.ServeHTTP(alphaRec, alphaReq)
	require.Equal(t, http.StatusOK, alphaRec.Code)

	var payResp struct {
		Message string            `json:"message"`
		URL     string            `json:"url"`
		Data    map[string]string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(alphaRec.Body.Bytes(), &payResp))
	require.Equal(t, "success", payResp.Message)
	tradeNo := payResp.Data["out_trade_no"]
	require.NotEmpty(t, tradeNo)

	alphaMerchant, err := model.GetActiveTenantPaymentMerchant(env.alphaTenant.ID, model.PaymentProviderEpay, model.MerchantEnvLive)
	require.NoError(t, err)
	assert.Contains(t, payResp.Data["notify_url"], "/api/payment/callback/"+url.PathEscape(alphaMerchant.CallbackRef)+"/epay_notify")
	assert.Equal(t, "https://example.com/api/subscription/epay/return", payResp.Data["return_url"])

	order := model.GetSubscriptionOrderByTradeNo(tradeNo)
	require.NotNil(t, order)
	assert.Equal(t, env.alphaTenant.ID, order.TenantID)
	assert.Equal(t, alphaMerchant.ID, order.PaymentMerchantID)

	// Helper to build signed EPay callback params using a given merchant config.
	buildCallbackForm := func(epayID, epayKey, _ string, outTradeNo, money string) url.Values {
		raw := map[string]string{
			"pid":          epayID,
			"trade_no":     "EPAY_" + outTradeNo,
			"out_trade_no": outTradeNo,
			"type":         "alipay",
			"name":         "test",
			"money":        money,
			"trade_status": "TRADE_SUCCESS",
		}
		keys := make([]string, 0, len(raw))
		for k := range raw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+raw[k])
		}
		sum := md5.Sum([]byte(strings.Join(parts, "&") + epayKey))
		sign := hex.EncodeToString(sum[:])

		form := url.Values{}
		for k, v := range raw {
			form.Set(k, v)
		}
		form.Set("sign", sign)
		form.Set("sign_type", "MD5")
		return form
	}

	// 3. Wrong merchant (beta) callback for alpha order is rejected.
	betaForm := buildCallbackForm("2002", "beta-epay-secret", "https://epay-beta.example.com", tradeNo, "29.90")
	wrongMerchantReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+betaMerchant.CallbackRef+"/epay_notify", strings.NewReader(betaForm.Encode()))
	wrongMerchantReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wrongMerchantRec := httptest.NewRecorder()
	router.ServeHTTP(wrongMerchantRec, wrongMerchantReq)
	assert.Equal(t, "fail", wrongMerchantRec.Body.String())
	assert.Equal(t, int64(0), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// 4. Legacy notify endpoint rejects non-default tenant order.
	legacyAttackForm := buildCallbackForm("9009", "default-epay-secret", "https://epay-default.example.com", tradeNo, "29.90")
	legacyAttackReq := httptest.NewRequest(http.MethodPost, "/api/subscription/epay/notify", strings.NewReader(legacyAttackForm.Encode()))
	legacyAttackReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	legacyAttackRec := httptest.NewRecorder()
	router.ServeHTTP(legacyAttackRec, legacyAttackReq)
	assert.Equal(t, "fail", legacyAttackRec.Body.String())

	// 5. Wrong amount on alpha callback is rejected.
	badAmtForm := buildCallbackForm("1001", "alpha-epay-secret", "https://epay-alpha.example.com", tradeNo, "1.00")
	badAmtReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/epay_notify", strings.NewReader(badAmtForm.Encode()))
	badAmtReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badAmtRec := httptest.NewRecorder()
	router.ServeHTTP(badAmtRec, badAmtReq)
	assert.Equal(t, "fail", badAmtRec.Body.String())

	// 6. Valid alpha notify succeeds and settles once; replay is idempotent.
	alphaForm := buildCallbackForm("1001", "alpha-epay-secret", "https://epay-alpha.example.com", tradeNo, "29.90")
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/epay_notify", strings.NewReader(alphaForm.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, "success", rec.Body.String())
	}
	assert.Equal(t, int64(1), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// 7. Browser return redirects to alpha's wallet page with ?tenant=alpha.
	retReq := httptest.NewRequest(http.MethodGet, "/api/subscription/epay/return?"+alphaForm.Encode(), nil)
	retRec := httptest.NewRecorder()
	router.ServeHTTP(retRec, retReq)
	assert.Equal(t, http.StatusFound, retRec.Code)
	assert.Equal(t, "https://example.com/wallet?pay=success&tenant=alpha", retRec.Header().Get("Location"))

	// 8. Legacy default-tenant order compatibility (TenantID=0, PaymentMerchantID=0).
	legacyTradeNo := "SUBUSR_LEGACY_EPAY_1"
	require.NoError(t, env.db.Create(&model.SubscriptionOrder{
		TenantID:          0,
		PaymentMerchantID: 0,
		UserId:            env.user.Id,
		PlanId:            env.defaultPlan.Id,
		Money:             env.defaultPlan.PriceAmount,
		TradeNo:           legacyTradeNo,
		PaymentMethod:     "alipay",
		PaymentProvider:   model.PaymentProviderEpay,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}).Error)
	legacyForm := buildCallbackForm("9009", "default-epay-secret", "https://epay-default.example.com", legacyTradeNo, "19.90")
	legacyRetReq := httptest.NewRequest(http.MethodGet, "/api/subscription/epay/return?"+legacyForm.Encode(), nil)
	legacyRetRec := httptest.NewRecorder()
	router.ServeHTTP(legacyRetRec, legacyRetReq)
	assert.Equal(t, http.StatusFound, legacyRetRec.Code)
	assert.Equal(t, "https://example.com/wallet?pay=success", legacyRetRec.Header().Get("Location"))
	assert.Equal(t, int64(1), countUserSubscriptionsForTenant(t, env.db, env.defaultTenant.ID, env.user.Id, env.defaultPlan.Id))
}

func TestTenantSubscriptionStripeFlowAndIsolation(t *testing.T) {
	env := setupSubscriptionPaymentTenantTestEnv(t)

	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "StripeApiSecret", "sk_test_alpha_123")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "StripeWebhookSecret", "whsec_alpha_secret")
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "StripeApiSecret", "sk_test_beta_456")
	setTenantOptionKV(t, env.db, env.betaTenant.ID, "StripeWebhookSecret", "whsec_beta_secret")

	oldCreator := stripeSubscriptionLinkCreator
	var capturedSecret, capturedSuccessURL, capturedCancelURL string
	stripeSubscriptionLinkCreator = func(settings *model.TenantStripeSettings, referenceId, customerId, email, priceId, successURL, cancelURL string) (string, error) {
		capturedSecret = settings.ApiSecret
		capturedSuccessURL = successURL
		capturedCancelURL = cancelURL
		return "https://checkout.stripe.com/c/pay/" + referenceId, nil
	}
	t.Cleanup(func() { stripeSubscriptionLinkCreator = oldCreator })

	betaMerchant, err := model.EnsureActiveTenantPaymentMerchant(
		env.betaTenant.ID,
		model.PaymentProviderStripe,
		model.MerchantEnvLive,
		`{"api_secret":"sk_test_beta_456","webhook_secret":"whsec_beta_secret"}`,
	)
	require.NoError(t, err)

	router := gin.New()
	router.POST("/api/subscription/stripe/pay", func(c *gin.Context) {
		c.Set("id", env.user.Id)
		c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleCommonUser})
		SubscriptionRequestStripePay(c)
	})
	router.POST("/api/payment/callback/:merchant_ref/:operation", TenantPaymentCallback)

	payReq := httptest.NewRequest(http.MethodPost, "/api/subscription/stripe/pay?tenant=alpha",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%d}`, env.alphaPlan.Id)))
	payRec := httptest.NewRecorder()
	router.ServeHTTP(payRec, payReq)
	require.Equal(t, http.StatusOK, payRec.Code)
	assert.Equal(t, "sk_test_alpha_123", capturedSecret)
	assert.Equal(t, "https://example.com/wallet?tenant=alpha", capturedSuccessURL)
	assert.Equal(t, "https://example.com/wallet?tenant=alpha", capturedCancelURL)

	var order model.SubscriptionOrder
	require.NoError(t, env.db.Where("tenant_id = ? AND plan_id = ?", env.alphaTenant.ID, env.alphaPlan.Id).First(&order).Error)
	alphaMerchant, err := model.GetActiveTenantPaymentMerchant(env.alphaTenant.ID, model.PaymentProviderStripe, model.MerchantEnvLive)
	require.NoError(t, err)
	assert.Equal(t, alphaMerchant.ID, order.PaymentMerchantID)

	eventPayload := []byte(fmt.Sprintf(`{
		"id": "evt_sub_alpha_1",
		"object": "event",
		"api_version": "2024-12-18.acacia",
		"type": "checkout.session.completed",
		"data": {
			"object": {
				"id": "cs_test_1",
				"status": "complete",
				"payment_status": "paid",
				"client_reference_id": %q,
				"customer": "cus_alpha_1",
				"amount_total": 2990,
				"currency": "usd"
			}
		}
	}`, order.TradeNo))

	ts := time.Now().Unix()
	// Cross-tenant / wrong merchant callback returns 403.
	betaReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+betaMerchant.CallbackRef+"/stripe_webhook", strings.NewReader(string(eventPayload)))
	betaReq.Header.Set("Stripe-Signature", signStripeTestPayload(eventPayload, "whsec_beta_secret", ts))
	betaRec := httptest.NewRecorder()
	router.ServeHTTP(betaRec, betaReq)
	assert.Equal(t, http.StatusForbidden, betaRec.Code)
	assert.Equal(t, int64(0), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// Valid alpha callback completes once; replay is idempotent.
	for range 2 {
		alphaCbReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/stripe_webhook", strings.NewReader(string(eventPayload)))
		alphaCbReq.Header.Set("Stripe-Signature", signStripeTestPayload(eventPayload, "whsec_alpha_secret", ts))
		alphaCbRec := httptest.NewRecorder()
		router.ServeHTTP(alphaCbRec, alphaCbReq)
		assert.Equal(t, http.StatusOK, alphaCbRec.Code)
	}
	assert.Equal(t, int64(1), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// Expired session marks a pending subscription order as expired.
	expTradeNo := "sub_ref_expired_alpha"
	require.NoError(t, env.db.Create(&model.SubscriptionOrder{
		TenantID:          env.alphaTenant.ID,
		PaymentMerchantID: alphaMerchant.ID,
		UserId:            env.user.Id,
		PlanId:            env.alphaPlan.Id,
		Money:             env.alphaPlan.PriceAmount,
		TradeNo:           expTradeNo,
		PaymentMethod:     model.PaymentMethodStripe,
		PaymentProvider:   model.PaymentProviderStripe,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}).Error)
	expPayload := []byte(fmt.Sprintf(`{
		"id": "evt_sub_exp_1",
		"object": "event",
		"api_version": "2024-12-18.acacia",
		"type": "checkout.session.expired",
		"data": {
			"object": {
				"id": "cs_test_exp_1",
				"client_reference_id": %q,
				"status": "expired"
			}
		}
	}`, expTradeNo))
	expReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/stripe_webhook", strings.NewReader(string(expPayload)))
	expReq.Header.Set("Stripe-Signature", signStripeTestPayload(expPayload, "whsec_alpha_secret", ts))
	expRec := httptest.NewRecorder()
	router.ServeHTTP(expRec, expReq)
	assert.Equal(t, http.StatusOK, expRec.Code)
	expOrder := model.GetSubscriptionOrderByTradeNo(expTradeNo)
	require.NotNil(t, expOrder)
	assert.Equal(t, common.TopUpStatusExpired, expOrder.Status)
}

func TestTenantSubscriptionCreemFlowAndIsolation(t *testing.T) {
	env := setupSubscriptionPaymentTenantTestEnv(t)

	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "CreemApiKey", "creem_alpha_key")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "CreemWebhookSecret", "creem_alpha_secret")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "CreemTestMode", "false")

	oldCreator := creemCheckoutCreator
	var capturedAPIKey string
	creemCheckoutCreator = func(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *CreemProduct, email string, username string) (string, error) {
		capturedAPIKey = cfg.ApiKey
		return "https://creem.io/checkout/" + referenceId, nil
	}
	t.Cleanup(func() { creemCheckoutCreator = oldCreator })

	betaMerchant, err := model.EnsureActiveTenantPaymentMerchant(
		env.betaTenant.ID,
		model.PaymentProviderCreem,
		model.MerchantEnvLive,
		`{"api_key":"creem_beta_key","webhook_secret":"creem_beta_secret","test_mode":false}`,
	)
	require.NoError(t, err)

	router := gin.New()
	router.POST("/api/subscription/creem/pay", func(c *gin.Context) {
		c.Set("id", env.user.Id)
		c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleCommonUser})
		SubscriptionRequestCreemPay(c)
	})
	router.POST("/api/payment/callback/:merchant_ref/:operation", TenantPaymentCallback)

	payReq := httptest.NewRequest(http.MethodPost, "/api/subscription/creem/pay?tenant=alpha",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%d}`, env.alphaPlan.Id)))
	payRec := httptest.NewRecorder()
	router.ServeHTTP(payRec, payReq)
	require.Equal(t, http.StatusOK, payRec.Code)
	assert.Equal(t, "creem_alpha_key", capturedAPIKey)

	var order model.SubscriptionOrder
	require.NoError(t, env.db.Where("tenant_id = ? AND plan_id = ?", env.alphaTenant.ID, env.alphaPlan.Id).First(&order).Error)
	alphaMerchant, err := model.GetActiveTenantPaymentMerchant(env.alphaTenant.ID, model.PaymentProviderCreem, model.MerchantEnvLive)
	require.NoError(t, err)
	assert.Equal(t, alphaMerchant.ID, order.PaymentMerchantID)

	webhookBody := fmt.Sprintf(`{
		"id": "evt_creem_1",
		"eventType": "checkout.completed",
		"created_at": 1700000000,
		"object": {
			"id": "chk_1",
			"object": "checkout",
			"request_id": %q,
			"order": {
				"id": "ord_creem_1",
				"status": "paid",
				"type": "subscription",
				"amount_paid": 2990,
				"currency": "USD"
			}
		}
	}`, order.TradeNo)

	// Wrong merchant rejected with 403.
	betaReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+betaMerchant.CallbackRef+"/creem_webhook", strings.NewReader(webhookBody))
	betaReq.Header.Set(CreemSignatureHeader, generateCreemSignature(webhookBody, "creem_beta_secret"))
	betaRec := httptest.NewRecorder()
	router.ServeHTTP(betaRec, betaReq)
	assert.Equal(t, http.StatusForbidden, betaRec.Code)

	// Valid alpha callback completes once; replay is idempotent.
	for range 2 {
		alphaCbReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/creem_webhook", strings.NewReader(webhookBody))
		alphaCbReq.Header.Set(CreemSignatureHeader, generateCreemSignature(webhookBody, "creem_alpha_secret"))
		alphaCbRec := httptest.NewRecorder()
		router.ServeHTTP(alphaCbRec, alphaCbReq)
		assert.Equal(t, http.StatusOK, alphaCbRec.Code)
	}
	assert.Equal(t, int64(1), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))
}

func TestTenantSubscriptionWaffoPancakeFlowAndProductConfig(t *testing.T) {
	env := setupSubscriptionPaymentTenantTestEnv(t)

	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "WaffoPancakeEnabled", "true")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "WaffoPancakeMerchantID", "MCH_ALPHA")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "WaffoPancakePrivateKey", "pk_alpha")
	setTenantOptionKV(t, env.db, env.alphaTenant.ID, "WaffoPancakeStoreID", "STORE_ALPHA")

	oldSessionCreator := waffoPancakeSessionCreator
	oldVerifier := waffoPancakeWebhookVerifier
	oldPlanProductCreator := waffoPancakePlanProductCreator
	oldCatalogLister := waffoPancakeCatalogLister
	t.Cleanup(func() {
		waffoPancakeSessionCreator = oldSessionCreator
		waffoPancakeWebhookVerifier = oldVerifier
		waffoPancakePlanProductCreator = oldPlanProductCreator
		waffoPancakeCatalogLister = oldCatalogLister
	})

	var createdReturnURL, createdStoreID string
	waffoPancakePlanProductCreator = func(ctx context.Context, merchantID, privateKey, storeID, name, amount, returnURL string) (string, error) {
		createdStoreID = storeID
		createdReturnURL = returnURL
		return "PROD_MINTED_ALPHA", nil
	}
	waffoPancakeCatalogLister = func(ctx context.Context, merchantID, privateKey string) (*service.WaffoPancakeCatalog, error) {
		return &service.WaffoPancakeCatalog{
			Stores: []service.WaffoPancakeCatalogStore{
				{
					ID:   "STORE_ALPHA",
					Name: "Alpha Store",
					OnetimeProducts: []service.WaffoPancakeCatalogProduct{
						{ID: "PROD_MINTED_ALPHA", Name: "Alpha Pro", Status: "active"},
					},
				},
			},
		}, nil
	}

	var sessionMerchantID string
	waffoPancakeSessionCreator = func(ctx context.Context, cfg model.WaffoPancakeMerchantConfig, params *service.WaffoPancakeCreateSessionParams) (*service.WaffoPancakeCheckoutSession, error) {
		sessionMerchantID = cfg.MerchantID
		return &service.WaffoPancakeCheckoutSession{
			SessionID:   "SES_ALPHA_1",
			CheckoutURL: "https://pancake.waffo.com/pay/SES_ALPHA_1",
		}, nil
	}

	betaMerchant, err := model.EnsureActiveTenantPaymentMerchant(
		env.betaTenant.ID,
		model.PaymentProviderWaffoPancake,
		model.MerchantEnvLive,
		`{"merchant_id":"MCH_BETA","private_key":"pk_beta","store_id":"STORE_BETA"}`,
	)
	require.NoError(t, err)

	router := gin.New()
	router.POST("/api/option/waffo-pancake/subscription-product", func(c *gin.Context) {
		switch c.Query("tenant") {
		case env.alphaTenant.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleAdminUser})
		case env.betaTenant.Slug:
			c.Set("tenant_scope", middleware.TenantScope{Tenant: env.betaTenant, Role: common.RoleAdminUser})
		}
		CreateWaffoPancakeSubscriptionProduct(c)
	})
	router.GET("/api/option/waffo-pancake/subscription-product-options", func(c *gin.Context) {
		c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleAdminUser})
		ListWaffoPancakeSubscriptionProductOptions(c)
	})
	router.POST("/api/subscription/waffo-pancake/pay", func(c *gin.Context) {
		c.Set("id", env.user.Id)
		c.Set("tenant_scope", middleware.TenantScope{Tenant: env.alphaTenant, Role: common.RoleCommonUser})
		SubscriptionRequestWaffoPancakePay(c)
	})
	router.POST("/api/payment/callback/:merchant_ref/:operation", TenantPaymentCallback)

	// 1. Product creation & listing use alpha's store and fallback return URL with ?tenant=alpha.
	prodReq := httptest.NewRequest(http.MethodPost, "/api/option/waffo-pancake/subscription-product?tenant=alpha",
		strings.NewReader(`{"name":"Alpha Pro","amount":"29.90"}`))
	prodRec := httptest.NewRecorder()
	router.ServeHTTP(prodRec, prodReq)
	require.Equal(t, http.StatusOK, prodRec.Code)
	assert.Contains(t, prodRec.Body.String(), "PROD_MINTED_ALPHA")
	assert.Equal(t, "STORE_ALPHA", createdStoreID)
	assert.Equal(t, "https://example.com/wallet?tenant=alpha", createdReturnURL)

	// Unconfigured beta tenant fails product creation.
	betaProdReq := httptest.NewRequest(http.MethodPost, "/api/option/waffo-pancake/subscription-product?tenant=beta",
		strings.NewReader(`{"name":"Beta Pro","amount":"39.90"}`))
	betaProdRec := httptest.NewRecorder()
	router.ServeHTTP(betaProdRec, betaProdReq)
	assert.Contains(t, betaProdRec.Body.String(), "Waffo Pancake is not fully configured")

	optReq := httptest.NewRequest(http.MethodGet, "/api/option/waffo-pancake/subscription-product-options?tenant=alpha", nil)
	optRec := httptest.NewRecorder()
	router.ServeHTTP(optRec, optReq)
	require.Equal(t, http.StatusOK, optRec.Code)
	assert.Contains(t, optRec.Body.String(), "PROD_MINTED_ALPHA")

	// 2. Alpha subscription payment creates order bound to alpha merchant.
	payReq := httptest.NewRequest(http.MethodPost, "/api/subscription/waffo-pancake/pay?tenant=alpha",
		strings.NewReader(fmt.Sprintf(`{"plan_id":%d}`, env.alphaPlan.Id)))
	payRec := httptest.NewRecorder()
	router.ServeHTTP(payRec, payReq)
	require.Equal(t, http.StatusOK, payRec.Code)
	assert.Equal(t, "MCH_ALPHA", sessionMerchantID)

	var order model.SubscriptionOrder
	require.NoError(t, env.db.Where("tenant_id = ? AND plan_id = ?", env.alphaTenant.ID, env.alphaPlan.Id).First(&order).Error)
	alphaMerchant, err := model.GetActiveTenantPaymentMerchant(env.alphaTenant.ID, model.PaymentProviderWaffoPancake, model.MerchantEnvLive)
	require.NoError(t, err)
	assert.Equal(t, alphaMerchant.ID, order.PaymentMerchantID)

	expectedBuyerIdentity := service.WaffoPancakeBuyerIdentityFromUserID(env.user.Id)
	waffoPancakeWebhookVerifier = func(rawBody, signature, expectedStoreID string) (*service.WaffoPancakeWebhookEvent, error) {
		return &service.WaffoPancakeWebhookEvent{
			ID:        "evt_wp_1",
			EventType: "order.completed",
			Mode:      "prod",
			Data: service.WaffoPancakeWebhookData{
				OrderID:                       "ORD_WP_1",
				OrderMerchantExternalID:       order.TradeNo,
				MerchantProvidedBuyerIdentity: expectedBuyerIdentity,
			},
		}, nil
	}

	// 3. Wrong env (test vs prod) does not settle.
	wrongEnvReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/waffo_pancake_webhook_test", strings.NewReader(`{}`))
	wrongEnvRec := httptest.NewRecorder()
	router.ServeHTTP(wrongEnvRec, wrongEnvReq)
	assert.Equal(t, http.StatusOK, wrongEnvRec.Code)
	assert.Equal(t, int64(0), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// 4. Wrong merchant (beta) does not settle.
	wrongMerchantReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+betaMerchant.CallbackRef+"/waffo_pancake_webhook_prod", strings.NewReader(`{}`))
	wrongMerchantRec := httptest.NewRecorder()
	router.ServeHTTP(wrongMerchantRec, wrongMerchantReq)
	assert.Equal(t, http.StatusOK, wrongMerchantRec.Code)
	assert.Equal(t, int64(0), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))

	// 5. Valid alpha prod webhook completes once; replay is idempotent.
	for range 2 {
		cbReq := httptest.NewRequest(http.MethodPost, "/api/payment/callback/"+alphaMerchant.CallbackRef+"/waffo_pancake_webhook_prod", strings.NewReader(`{}`))
		cbRec := httptest.NewRecorder()
		router.ServeHTTP(cbRec, cbReq)
		assert.Equal(t, http.StatusOK, cbRec.Code)
	}
	assert.Equal(t, int64(1), countUserSubscriptionsForTenant(t, env.db, env.alphaTenant.ID, env.user.Id, env.alphaPlan.Id))
	assert.NotEmpty(t, strconv.Itoa(order.Id))
}
