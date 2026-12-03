package router

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func generateTestRSAKeys(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	privDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(privDER), base64.StdEncoding.EncodeToString(pubDER)
}

func TestTenantPaymentMerchantsAndEpayEndToEnd(t *testing.T) {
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
	origPayAddr := operation_setting.PayAddress
	origCallbackAddr := operation_setting.CustomCallbackAddress
	origEpayID := operation_setting.EpayId
	origEpayKey := operation_setting.EpayKey
	origPrice := operation_setting.Price
	origMinTopUp := operation_setting.MinTopUp
	origPayMethods := operation_setting.PayMethodsCopy()
	origPaymentSetting := *operation_setting.GetPaymentSetting()
	origTopupGroupRatio := common.TopupGroupRatio2JSONString()
	origQuotaPerUnit := common.QuotaPerUnit

	common.QuotaPerUnit = 500_000
	system_setting.ServerAddress = "https://site.example.com"
	t.Cleanup(func() {
		system_setting.ServerAddress = origServerAddr
		operation_setting.PayAddress = origPayAddr
		operation_setting.CustomCallbackAddress = origCallbackAddr
		operation_setting.EpayId = origEpayID
		operation_setting.EpayKey = origEpayKey
		operation_setting.Price = origPrice
		operation_setting.MinTopUp = origMinTopUp
		operation_setting.PayMethods = origPayMethods
		*operation_setting.GetPaymentSetting() = origPaymentSetting
		_ = common.UpdateTopupGroupRatioByJSONString(origTopupGroupRatio)
		common.QuotaPerUnit = origQuotaPerUnit
		common.OptionMapRWMutex.Lock()
		common.OptionMap = origOptionMap
		common.OptionMapRWMutex.Unlock()
		model.CaptureTenantOptionDefaults()
	})

	// Platform-level payment compliance must be enabled by platform Root.
	tenants := []model.Tenant{
		{Slug: "default", Name: "Default", Status: common.UserStatusEnabled},
		{Slug: "alpha", Name: "Alpha", Status: common.UserStatusEnabled},
		{Slug: "beta", Name: "Beta", Status: common.UserStatusEnabled},
	}
	for i := range tenants {
		require.NoError(t, model.DB.Create(&tenants[i]).Error)
	}

	platformRoot := &model.User{Username: "plat-root", AffCode: "pr1", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Group: "default", Quota: 100_000, AuthVersion: 1}
	alphaRoot := &model.User{Username: "alpha-pay-root", AffCode: "apr1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	betaRoot := &model.User{Username: "beta-pay-root", AffCode: "bpr1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	caller := &model.User{Username: "pay-caller", AffCode: "pc1", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", Quota: 100_000, AuthVersion: 1}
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

	// Enable payment compliance via option updates (same state as ConfirmPaymentCompliance).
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

	// Default tenant MD5 merchant.
	for _, kv := range [][2]string{
		{"PayAddress", "https://pay-default.example.com"},
		{"EpayId", "def_pid"},
		{"EpayKey", "def_secret_1"},
		{"payment_setting.epay_sign_type", "MD5"},
		{"Price", "7.3"},
		{"MinTopUp", "1"},
		{"PayMethods", `[{"name":"Alipay","type":"alipay"}]`},
	} {
		rec := putOpt(platformAuth, "", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// Alpha tenant MD5 merchant with custom TopupGroupRatio (vip=2) and discount (20 -> 0.5).
	for _, kv := range [][2]string{
		{"PayAddress", "https://pay-alpha.example.com"},
		{"CustomCallbackAddress", "https://alpha-cb.example.com"},
		{"EpayId", "alpha_pid"},
		{"EpayKey", "alpha_secret_1"},
		{"payment_setting.epay_sign_type", "MD5"},
		{"Price", "7"},
		{"MinTopUp", "1"},
		{"TopupGroupRatio", `{"default":1,"vip":2}`},
		{"payment_setting.amount_discount", `{"20":0.5}`},
		{"PayMethods", `[{"name":"Alipay","type":"alipay"},{"name":"Wechat","type":"wxpay"}]`},
	} {
		rec := putOpt(alphaAuth, "alpha", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// Beta tenant RSA merchant.
	betaMerchantPriv, betaMerchantPub := generateTestRSAKeys(t)
	betaPlatformPriv, betaPlatformPub := generateTestRSAKeys(t)
	for _, kv := range [][2]string{
		{"PayAddress", "https://pay-beta.example.com"},
		{"EpayId", "beta_pid"},
		{"payment_setting.epay_merchant_private_key", betaMerchantPriv},
		{"payment_setting.epay_platform_public_key", betaPlatformPub},
		{"payment_setting.epay_sign_type", "RSA"},
		{"Price", "8"},
		{"MinTopUp", "2"},
		{"PayMethods", `[{"name":"Alipay","type":"alipay"}]`},
	} {
		rec := putOpt(betaAuth, "beta", kv[0], kv[1])
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"success":true`, kv[0])
	}

	// Tenant option GET must expose public merchant fields + read-only compliance status, never raw secret keys.
	getAlphaOpt := doJSONRequest(t, engine, http.MethodGet, "/api/option/?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, getAlphaOpt.Code)
	assert.Contains(t, getAlphaOpt.Body.String(), "alpha_pid")
	assert.Contains(t, getAlphaOpt.Body.String(), "payment_setting.compliance_confirmed")
	assert.NotContains(t, getAlphaOpt.Body.String(), "alpha_secret_1")

	getBetaOpt := doJSONRequest(t, engine, http.MethodGet, "/api/option/?tenant=beta", betaAuth, "")
	require.Equal(t, http.StatusOK, getBetaOpt.Code)
	assert.NotContains(t, getBetaOpt.Body.String(), betaMerchantPriv)

	// Platform-only infrastructure options (e.g. RegisterEnabled) remain rejected on non-default tenants.
	platDenied := putOpt(alphaAuth, "alpha", "RegisterEnabled", "false")
	assert.Equal(t, http.StatusBadRequest, platDenied.Code)

	// 1) TopUpInfo and Amount calculation per tenant.
	infoAlpha := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup/info?tenant=alpha", callerAuth, "")
	require.Equal(t, http.StatusOK, infoAlpha.Code)
	assert.Contains(t, infoAlpha.Body.String(), `"enable_online_topup":true`)
	assert.Contains(t, infoAlpha.Body.String(), `"enable_stripe_topup":false`)
	assert.Contains(t, infoAlpha.Body.String(), "Wechat")

	infoBeta := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup/info?tenant=beta", callerAuth, "")
	require.Equal(t, http.StatusOK, infoBeta.Code)
	assert.NotContains(t, infoBeta.Body.String(), "Wechat")

	// Alpha caller is in group "vip" (TopupGroupRatio=2), Price=7, amount=20 (discount=0.5) => 20 * 7 * 2 * 0.5 = 140.00.
	amtAlpha := doJSONRequest(t, engine, http.MethodPost, "/api/user/amount?tenant=alpha", callerAuth, `{"amount":20}`)
	require.Equal(t, http.StatusOK, amtAlpha.Code)
	assert.Contains(t, amtAlpha.Body.String(), `"data":"140.00"`)

	// Beta caller respects MinTopUp=2 (amount=1 rejected) and calculates 2 * 8 = 16.00.
	amtBetaTooSmall := doJSONRequest(t, engine, http.MethodPost, "/api/user/amount?tenant=beta", callerAuth, `{"amount":1}`)
	assert.Contains(t, amtBetaTooSmall.Body.String(), `"message":"error"`)
	amtBeta := doJSONRequest(t, engine, http.MethodPost, "/api/user/amount?tenant=beta", callerAuth, `{"amount":2}`)
	require.Equal(t, http.StatusOK, amtBeta.Code)
	assert.Contains(t, amtBeta.Body.String(), `"data":"16.00"`)

	// 2) Create orders in Alpha, Beta, and Default tenants.
	type payResp struct {
		Message string            `json:"message"`
		Data    map[string]string `json:"data"`
		URL     string            `json:"url"`
	}
	createOrder := func(slug string, amount int) (payResp, model.TopUp, model.TenantPaymentMerchant) {
		target := "/api/user/pay"
		if slug != "" {
			target += "?tenant=" + slug
		}
		rec := doJSONRequest(t, engine, http.MethodPost, target, callerAuth, fmt.Sprintf(`{"amount":%d,"payment_method":"alipay"}`, amount))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var pr payResp
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &pr))
		require.Equal(t, "success", pr.Message, rec.Body.String())
		tradeNo := pr.Data["out_trade_no"]
		require.NotEmpty(t, tradeNo)
		order := model.GetTopUpByTradeNo(tradeNo)
		require.NotNil(t, order)
		merchant, err := model.GetTenantPaymentMerchantByID(order.PaymentMerchantID)
		require.NoError(t, err)
		return pr, *order, *merchant
	}

	respA1, orderA1, merchantA1 := createOrder("alpha", 20)
	respB1, orderB1, merchantB1 := createOrder("beta", 2)
	_, orderD1, merchantD1 := createOrder("", 3)

	assert.Equal(t, tenants[1].ID, orderA1.TenantID)
	assert.Equal(t, tenants[2].ID, orderB1.TenantID)
	assert.Equal(t, tenants[0].ID, orderD1.TenantID)
	assert.NotEqual(t, merchantA1.CallbackRef, merchantB1.CallbackRef)
	assert.Contains(t, respA1.Data["notify_url"], "https://alpha-cb.example.com/api/payment/callback/"+merchantA1.CallbackRef+"/epay_notify")
	assert.Contains(t, respA1.Data["return_url"], "tenant=alpha")
	assert.Contains(t, respB1.Data["notify_url"], "/api/payment/callback/"+merchantB1.CallbackRef+"/epay_notify")
	assert.Contains(t, respB1.Data["return_url"], "tenant=beta")

	signMD5 := func(pid, secret string, fields map[string]string) string {
		cl, err := epay.NewClient(&epay.Config{PartnerID: pid, Key: secret}, "https://pay.example.com")
		require.NoError(t, err)
		signed, err := cl.SignParams(fields)
		require.NoError(t, err)
		form := url.Values{}
		for k, v := range signed {
			form.Set(k, v)
		}
		return form.Encode()
	}

	callNotify := func(path string, formBody string) string {
		rec := doJSONRequest(t, engine, http.MethodPost, path, "", formBody, [2]string{"Content-Type", "application/x-www-form-urlencoded"})
		return rec.Body.String()
	}

	alphaNotifyPath := "/api/payment/callback/" + merchantA1.CallbackRef + "/epay_notify"
	betaNotifyPath := "/api/payment/callback/" + merchantB1.CallbackRef + "/epay_notify"

	// 3) Reject wrong merchant, tampered amount, bad signature, and legacy callback targeting non-default order.
	wrongMerchantBody := signMD5("alpha_pid", "alpha_secret_1", map[string]string{
		"type": "alipay", "money": "16.00", "name": "TUC2", "out_trade_no": orderB1.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "fail", callNotify(alphaNotifyPath, wrongMerchantBody))

	tamperedMoneyBody := signMD5("alpha_pid", "alpha_secret_1", map[string]string{
		"type": "alipay", "money": "1.00", "name": "TUC20", "out_trade_no": orderA1.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "fail", callNotify(alphaNotifyPath, tamperedMoneyBody))

	badSigBody := "pid=alpha_pid&type=alipay&money=140.00&name=TUC20&out_trade_no=" + orderA1.TradeNo + "&trade_status=TRADE_SUCCESS&sign=bad&sign_type=MD5"
	assert.Equal(t, "fail", callNotify(alphaNotifyPath, badSigBody))

	// Even if signed with default tenant key, legacy /api/user/epay/notify rejects non-default order.
	legacyAttackBody := signMD5("def_pid", "def_secret_1", map[string]string{
		"type": "alipay", "money": "140.00", "name": "TUC20", "out_trade_no": orderA1.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "fail", callNotify("/api/user/epay/notify", legacyAttackBody))

	// Verify zero balance changes after all rejected callbacks.
	acctA, _ := model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	acctB, _ := model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	assert.Equal(t, 100_000, acctA.Quota)
	assert.Equal(t, 100_000, acctB.Quota)

	// 4) Valid Alpha callback settles once and duplicates are idempotent.
	validAlphaBody := signMD5("alpha_pid", "alpha_secret_1", map[string]string{
		"type": "alipay", "money": "140.00", "name": "TUC20", "out_trade_no": orderA1.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "success", callNotify(alphaNotifyPath, validAlphaBody))
	assert.Equal(t, "success", callNotify(alphaNotifyPath, validAlphaBody))

	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	acctB, _ = model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	defUser, _ := model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+20*500_000, acctA.Quota)
	assert.Equal(t, 100_000, acctB.Quota)
	assert.Equal(t, 100_000, defUser.Quota)

	// 5) Merchant credential rotation: create pending order BEFORE rotation, rotate Alpha secret, create new order,
	//    then confirm the older pending order still settles via its original rotated merchant ref and key.
	_, orderA_preRotate, merchantA_preRotate := createOrder("alpha", 5) // 5 * 7 * 2 * 1 = 70.00
	assert.Equal(t, merchantA1.ID, merchantA_preRotate.ID)

	recRotate := putOpt(alphaAuth, "alpha", "EpayKey", "alpha_secret_2")
	require.Equal(t, http.StatusOK, recRotate.Code)
	_, orderA_postRotate, merchantA_postRotate := createOrder("alpha", 6) // 6 * 7 * 2 = 84.00
	assert.NotEqual(t, merchantA_preRotate.ID, merchantA_postRotate.ID)
	assert.NotEqual(t, merchantA_preRotate.CallbackRef, merchantA_postRotate.CallbackRef)

	var rotatedRow model.TenantPaymentMerchant
	require.NoError(t, model.DB.First(&rotatedRow, merchantA_preRotate.ID).Error)
	assert.Equal(t, model.MerchantStatusRotated, rotatedRow.Status)

	// Pre-rotation pending order settles through its original callback ref and old secret;
	// hitting the NEW merchant callback ref for the OLD order is rejected.
	preRotateWrongRef := signMD5("alpha_pid", "alpha_secret_2", map[string]string{
		"type": "alipay", "money": "70.00", "name": "TUC5", "out_trade_no": orderA_preRotate.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "fail", callNotify("/api/payment/callback/"+merchantA_postRotate.CallbackRef+"/epay_notify", preRotateWrongRef))

	preRotateValid := signMD5("alpha_pid", "alpha_secret_1", map[string]string{
		"type": "alipay", "money": "70.00", "name": "TUC5", "out_trade_no": orderA_preRotate.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "success", callNotify("/api/payment/callback/"+merchantA_preRotate.CallbackRef+"/epay_notify", preRotateValid))
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+25*500_000, acctA.Quota)

	// 6) Default tenant legacy order (tenant_id=0, payment_merchant_id=0) & default rotation fallback on /api/user/epay/notify.
	legacyDBOrder := &model.TopUp{
		UserId:          caller.Id,
		Amount:          4,
		Money:           29.20,
		TradeNo:         "LEGACY_ORDER_DEFAULT_1",
		PaymentMethod:   "alipay",
		PaymentProvider: model.PaymentProviderEpay,
		CreateTime:      time.Now().Unix(),
		Status:          common.TopUpStatusPending,
	}
	require.NoError(t, legacyDBOrder.Insert())

	legacyNotifyBody := signMD5("def_pid", "def_secret_1", map[string]string{
		"type": "alipay", "money": "29.20", "name": "TUC4", "out_trade_no": legacyDBOrder.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "success", callNotify("/api/user/epay/notify", legacyNotifyBody))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+4*500_000, defUser.Quota)

	// Rotate default merchant key while orderD1 (bound to merchantD1) is still pending; /api/user/epay/notify falls back to orderD1's original merchant.
	recDefRotate := putOpt(platformAuth, "", "EpayKey", "def_secret_2")
	require.Equal(t, http.StatusOK, recDefRotate.Code)
	assert.Equal(t, tenants[0].ID, orderD1.TenantID)
	assert.Equal(t, merchantD1.ID, orderD1.PaymentMerchantID)

	defaultOldOrderBody := signMD5("def_pid", "def_secret_1", map[string]string{
		"type": "alipay", "money": "21.90", "name": "TUC3", "out_trade_no": orderD1.TradeNo, "trade_status": epay.StatusTradeSuccess,
	})
	assert.Equal(t, "success", callNotify("/api/user/epay/notify", defaultOldOrderBody))
	defUser, _ = model.GetUserById(caller.Id, false)
	assert.Equal(t, 100_000+7*500_000, defUser.Quota)

	// 7) Admin order listing & manual completion isolation per tenant.
	alphaOrders := doJSONRequest(t, engine, http.MethodGet, "/api/user/topup?tenant=alpha", alphaAuth, "")
	require.Equal(t, http.StatusOK, alphaOrders.Code)
	assert.Contains(t, alphaOrders.Body.String(), orderA1.TradeNo)
	assert.Contains(t, alphaOrders.Body.String(), orderA_postRotate.TradeNo)
	assert.NotContains(t, alphaOrders.Body.String(), orderB1.TradeNo)
	assert.NotContains(t, alphaOrders.Body.String(), orderD1.TradeNo)

	// Alpha admin cannot complete Beta's order.
	crossComplete := doJSONRequest(t, engine, http.MethodPost, "/api/user/topup/complete?tenant=alpha", alphaAuth, fmt.Sprintf(`{"trade_no":%q}`, orderB1.TradeNo))
	assert.Contains(t, crossComplete.Body.String(), `"success":false`)

	// Alpha admin completes Alpha's pending post-rotation order; Alpha wallet gets +6*500k and TopUp log carries Alpha tenant_id.
	selfComplete := doJSONRequest(t, engine, http.MethodPost, "/api/user/topup/complete?tenant=alpha", alphaAuth, fmt.Sprintf(`{"trade_no":%q}`, orderA_postRotate.TradeNo))
	require.Equal(t, http.StatusOK, selfComplete.Code)
	assert.Contains(t, selfComplete.Body.String(), `"success":true`)
	acctA, _ = model.GetTenantUserAccount(tenants[1].ID, caller.Id)
	assert.Equal(t, 100_000+31*500_000, acctA.Quota)

	var alphaTopUpLogCount int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[1].ID, model.LogTypeTopup).Count(&alphaTopUpLogCount).Error)
	assert.GreaterOrEqual(t, alphaTopUpLogCount, int64(3))

	// 8) Disabled tenant rejects new checkout creation, while its in-flight RSA pending order still settles via callback.
	require.NoError(t, model.DB.Model(&model.Tenant{}).Where("id = ?", tenants[2].ID).Update("status", common.UserStatusDisabled).Error)
	disabledCheckout := doJSONRequest(t, engine, http.MethodPost, "/api/user/pay?tenant=beta", callerAuth, `{"amount":2,"payment_method":"alipay"}`)
	assert.NotEqual(t, http.StatusOK, disabledCheckout.Code)

	betaPlatformClient, err := epay.NewClient(&epay.Config{
		PartnerID:          "beta_pid",
		SignType:           epay.SignTypeRSA,
		MerchantPrivateKey: betaPlatformPriv,
		PlatformPublicKey:  betaMerchantPub,
	}, "https://pay-beta.example.com")
	require.NoError(t, err)
	rsaSignedParams, err := betaPlatformClient.SignParams(map[string]string{
		"type":         "alipay",
		"money":        "16.00",
		"name":         "TUC2",
		"out_trade_no": orderB1.TradeNo,
		"trade_status": epay.StatusTradeSuccess,
	})
	require.NoError(t, err)
	rsaForm := url.Values{}
	for k, v := range maps.Clone(rsaSignedParams) {
		rsaForm.Set(k, v)
	}
	assert.Equal(t, "success", callNotify(betaNotifyPath, rsaForm.Encode()))
	acctB, _ = model.GetTenantUserAccount(tenants[2].ID, caller.Id)
	assert.Equal(t, 100_000+2*500_000, acctB.Quota)

	// Sanity-check tenant logs exclude Beta top-up log from Alpha.
	var betaTopUpLogCount int64
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("tenant_id = ? AND type = ?", tenants[2].ID, model.LogTypeTopup).Count(&betaTopUpLogCount).Error)
	assert.EqualValues(t, 1, betaTopUpLogCount)
	assert.False(t, strings.Contains(alphaOrders.Body.String(), legacyDBOrder.TradeNo))
}
