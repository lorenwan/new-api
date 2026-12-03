package router

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/waffo-com/waffo-go/core"
	"github.com/waffo-com/waffo-go/types/order"
	"github.com/waffo-com/waffo-go/utils"
	pancake "github.com/waffo-com/waffo-pancake-sdk-go"
	"gorm.io/gorm"
)

// TENANT_PAYMENT_TEST_DSN must name a dedicated empty database; unset runs SQLite.
func TestTenantWaffoPaymentsEndToEnd(t *testing.T) {
	engine, tenants, user, _ := setupTenantTokenRouterTest(t, os.Getenv("TENANT_PAYMENT_TEST_DSN"))
	require.NoError(t, model.DB.AutoMigrate(&model.TopUp{}, &model.TenantPaymentMerchant{}, &model.QuotaData{}))
	require.NoError(t, model.DB.AutoMigrate(&model.TopUp{}, &model.TenantPaymentMerchant{}, &model.QuotaData{}))
	common.OptionMapRWMutex.RLock()
	originalOptions := maps.Clone(common.OptionMap)
	common.OptionMapRWMutex.RUnlock()
	originalCompliance := *operation_setting.GetPaymentSetting()
	originalGeneral := *operation_setting.GetGeneralSetting()
	originalQuotaPerUnit := common.QuotaPerUnit
	originalServer := system_setting.ServerAddress
	originalWaffo := setting.WaffoApiKey
	originalWaffoSettings, err := model.GetTenantWaffoSettings(0, true)
	require.NoError(t, err)
	originalPancakeProduct := setting.WaffoPancakeProductID
	originalPancakeStore := setting.WaffoPancakeStoreID
	originalPancakeMerchant := setting.WaffoPancakeMerchantID
	originalPancakeKey := setting.WaffoPancakePrivateKey
	t.Cleanup(func() {
		*operation_setting.GetPaymentSetting() = originalCompliance
		*operation_setting.GetGeneralSetting() = originalGeneral
		common.QuotaPerUnit = originalQuotaPerUnit
		system_setting.ServerAddress = originalServer
		setting.WaffoApiKey = originalWaffo
		setting.WaffoPancakeStoreID = originalPancakeStore
		setting.WaffoPancakeProductID = originalPancakeProduct
		setting.WaffoEnabled = originalWaffoSettings.Enabled
		setting.WaffoSandbox = originalWaffoSettings.Sandbox
		setting.WaffoPrivateKey = originalWaffoSettings.PrivateKey
		setting.WaffoPublicCert = originalWaffoSettings.PublicCert
		setting.WaffoPancakeMerchantID = originalPancakeMerchant
		setting.WaffoPancakePrivateKey = originalPancakeKey
		common.OptionMapRWMutex.Lock()
		common.OptionMap = originalOptions
		common.OptionMapRWMutex.Unlock()
		model.CaptureTenantOptionDefaults()
	})
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	common.QuotaPerUnit = 500_000
	system_setting.ServerAddress = "https://payments.example.com"
	require.NoError(t, model.UpdateOption("payment_setting.compliance_confirmed", "true"))
	require.NoError(t, model.UpdateOption("payment_setting.compliance_terms_version", operation_setting.CurrentComplianceTermsVersion))
	model.CaptureTenantOptionDefaults()
	privateKey, publicKey := generateTestRSAKeys(t)
	wrongPrivate, wrongPublic := generateTestRSAKeys(t)
	auth := authBearerForUser(t, user.Id)
	alpha := tenants[1]
	beta := tenants[2]
	for _, tenant := range []model.Tenant{alpha, beta} {
		for key, value := range map[string]string{
			"WaffoEnabled": "true", "WaffoApiKey": tenant.Slug + "-api", "WaffoPrivateKey": privateKey,
			"WaffoPublicCert": publicKey, "WaffoMerchantId": tenant.Slug + "-merchant", "WaffoCurrency": "USD",
			"WaffoUnitPrice": "2", "WaffoMinTopUp": "1", "TopupGroupRatio": `{"default":0.5}`,
			"WaffoPancakeMerchantID": tenant.Slug + "-pancake", "WaffoPancakePrivateKey": privateKey,
			"WaffoPancakeStoreID": tenant.Slug + "-store", "WaffoPancakeProductID": tenant.Slug + "-product",
		} {
			require.NoError(t, model.UpdateTenantOption(tenant.ID, key, value))
		}
	}
	// A tenant's settings do not enable the platform's legacy endpoint.
	setting.WaffoApiKey = ""
	var createdWaffo order.CreateOrderParams
	t.Cleanup(controller.SetWaffoOrderCreatorForTest(func(_ context.Context, cfg model.WaffoMerchantConfig, params *order.CreateOrderParams) (string, error) {
		assert.Equal(t, alpha.Slug+"-merchant", cfg.MerchantId)
		assert.Equal(t, "USD", params.OrderCurrency)
		assert.Equal(t, "10.00", params.OrderAmount)
		assert.Contains(t, params.SuccessRedirectURL, "tenant=alpha")
		createdWaffo = *params
		return "https://checkout.example.com/waffo", nil
	}))
	rec := doJSONRequest(t, engine, http.MethodPost, "/api/user/waffo/pay?tenant=alpha", auth, `{"amount":10}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"message":"success"`)
	waffoOrder := model.GetTopUpByTradeNo(createdWaffo.MerchantOrderID)
	require.NotNil(t, waffoOrder)
	require.Equal(t, alpha.ID, waffoOrder.TenantID)
	waffoMerchant, err := model.GetTenantPaymentMerchantByID(waffoOrder.PaymentMerchantID)
	require.NoError(t, err)
	waffoPath := "/api/payment/callback/" + waffoMerchant.CallbackRef + "/waffo_webhook"
	assert.Equal(t, system_setting.ServerAddress+waffoPath, createdWaffo.NotifyURL)
	payload, err := common.Marshal(map[string]any{"eventType": core.EventPayment, "result": core.PaymentNotificationResult{MerchantOrderID: waffoOrder.TradeNo, OrderStatus: "PAY_SUCCESS", OrderCurrency: "USD", OrderAmount: "10.00"}})
	require.NoError(t, err)
	signature, err := utils.Sign(string(payload), privateKey)
	require.NoError(t, err)
	badSignature, err := utils.Sign(string(payload), wrongPrivate)
	require.NoError(t, err)
	rec = doJSONRequest(t, engine, http.MethodPost, waffoPath, "", string(payload), [2]string{"X-SIGNATURE", badSignature})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	// Another tenant with the same public key still cannot claim this order.
	betaConfig, err := model.MarshalWaffoMerchantConfig(model.WaffoMerchantConfig{ApiKey: "beta", PrivateKey: privateKey, PublicCert: publicKey})
	require.NoError(t, err)
	betaMerchant, err := model.EnsureActiveTenantPaymentMerchant(beta.ID, model.PaymentProviderWaffo, model.MerchantEnvLive, betaConfig)
	require.NoError(t, err)
	rec = doJSONRequest(t, engine, http.MethodPost, "/api/payment/callback/"+betaMerchant.CallbackRef+"/waffo_webhook", "", string(payload), [2]string{"X-SIGNATURE", signature})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(waffoOrder.TradeNo).Status)
	// Reject a registry environment/config disagreement before settlement.
	require.NoError(t, model.DB.Model(waffoMerchant).Update("environment", model.MerchantEnvSandbox).Error)
	rec = doJSONRequest(t, engine, http.MethodPost, waffoPath, "", string(payload), [2]string{"X-SIGNATURE", signature})
	assert.Equal(t, http.StatusForbidden, rec.Code)
	require.NoError(t, model.DB.Model(waffoMerchant).Update("environment", model.MerchantEnvLive).Error)
	// The legacy Waffo path cannot use a tenant order to select a fallback key.
	setting.WaffoEnabled = true
	setting.WaffoSandbox = false
	setting.WaffoApiKey = "platform-api"
	setting.WaffoPrivateKey = wrongPrivate
	setting.WaffoPublicCert = wrongPublic
	rec = doJSONRequest(t, engine, http.MethodPost, "/api/waffo/webhook", "", string(payload), [2]string{"X-SIGNATURE", signature})
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(waffoOrder.TradeNo).Status)
	// Configuration rotation preserves the old callback for in-flight orders.
	rotatedConfig, err := model.MarshalWaffoMerchantConfig(model.WaffoMerchantConfig{ApiKey: "new-api-key", PrivateKey: wrongPrivate, PublicCert: publicKey})
	require.NoError(t, err)
	_, err = model.EnsureActiveTenantPaymentMerchant(alpha.ID, model.PaymentProviderWaffo, model.MerchantEnvLive, rotatedConfig)
	require.NoError(t, err)
	for range 2 {
		rec = doJSONRequest(t, engine, http.MethodPost, waffoPath, "", string(payload), [2]string{"X-SIGNATURE", signature})
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, utils.Verify(rec.Body.String(), rec.Header().Get("X-SIGNATURE"), publicKey))
	}
	assert.Equal(t, common.TopUpStatusSuccess, model.GetTopUpByTradeNo(waffoOrder.TradeNo).Status)

	// Pancake uses the real SDK signature verifier with a fixture public key.
	publicDER, err := base64.StdEncoding.DecodeString(publicKey)
	require.NoError(t, err)
	publicPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	t.Cleanup(controller.SetWaffoPancakeWebhookVerifierForTest(func(payload, header, store string) (*service.WaffoPancakeWebhookEvent, error) {
		event, err := pancake.VerifyWebhookTyped[pancake.WebhookEventData](payload, header, &pancake.VerifyWebhookOptions{PublicKey: publicPEM})
		if err != nil {
			return nil, err
		}
		if event.StoreID != store {
			return nil, service.ErrWaffoPancakeStoreMismatch
		}
		return &service.WaffoPancakeWebhookEvent{ID: event.ID, EventType: string(event.EventType), Mode: string(event.Mode), StoreID: event.StoreID, Data: service.WaffoPancakeWebhookData{OrderID: event.Data.OrderID, OrderMerchantExternalID: *event.Data.OrderMerchantExternalID, MerchantProvidedBuyerIdentity: *event.Data.MerchantProvidedBuyerIdentity}}, nil
	}))
	var pancakeParams service.WaffoPancakeCreateSessionParams
	t.Cleanup(controller.SetWaffoPancakeSessionCreatorForTest(func(_ context.Context, cfg model.WaffoPancakeMerchantConfig, params *service.WaffoPancakeCreateSessionParams) (*service.WaffoPancakeCheckoutSession, error) {
		assert.Equal(t, "alpha-store", cfg.StoreID)
		assert.Equal(t, "alpha-product", params.ProductID)
		assert.Equal(t, "5.00", params.PriceSnapshot.Amount)
		pancakeParams = *params
		return &service.WaffoPancakeCheckoutSession{SessionID: "session", CheckoutURL: "https://checkout.example.com/pancake"}, nil
	}))
	rec = doJSONRequest(t, engine, http.MethodPost, "/api/user/waffo-pancake/pay?tenant=alpha", auth, `{"amount":10}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"message":"success"`)
	pancakeOrder := model.GetTopUpByTradeNo(pancakeParams.OrderMerchantExternalID)
	require.NotNil(t, pancakeOrder)
	pancakeMerchant, err := model.GetTenantPaymentMerchantByID(pancakeOrder.PaymentMerchantID)
	require.NoError(t, err)
	pancakeBase := "/api/payment/callback/" + pancakeMerchant.CallbackRef + "/waffo_pancake_webhook_"
	sendPancake := func(path, mode, store, buyer, key string) int {
		t.Helper()
		payload, err := common.Marshal(map[string]any{"id": "event-1", "eventType": "order.completed", "mode": mode, "storeId": store, "data": map[string]any{"orderId": "ORD_test", "orderMerchantExternalId": pancakeOrder.TradeNo, "merchantProvidedBuyerIdentity": buyer}})
		require.NoError(t, err)
		timestamp := fmt.Sprint(time.Now().UnixMilli())
		sig, err := utils.Sign(timestamp+"."+string(payload), key)
		require.NoError(t, err)
		return doJSONRequest(t, engine, http.MethodPost, path, "", string(payload), [2]string{"X-Waffo-Signature", "t=" + timestamp + ",v1=" + sig}).Code
	}
	buyer := service.WaffoPancakeBuyerIdentityFromUserID(user.Id)
	assert.Equal(t, http.StatusUnauthorized, sendPancake(pancakeBase+"prod", "prod", "alpha-store", buyer, wrongPrivate))
	for _, bad := range []struct{ path, mode, store, buyer string }{
		{pancakeBase + "test", "prod", "alpha-store", buyer},
		{pancakeBase + "prod", "prod", "beta-store", buyer},
		{pancakeBase + "prod", "prod", "alpha-store", "wrong-buyer"},
	} {
		sendPancake(bad.path, bad.mode, bad.store, bad.buyer, privateKey)
		assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(pancakeOrder.TradeNo).Status)
	}
	// Legacy callback must not fall back to a non-default tenant merchant.
	setting.WaffoPancakeMerchantID = "platform-merchant"
	setting.WaffoPancakePrivateKey = privateKey
	setting.WaffoPancakeStoreID = "platform-store"
	setting.WaffoPancakeProductID = "platform-product"
	assert.Equal(t, http.StatusUnauthorized, sendPancake("/api/waffo-pancake/webhook/prod", "prod", "alpha-store", buyer, privateKey))
	assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(pancakeOrder.TradeNo).Status)
	for range 2 {
		assert.Equal(t, http.StatusOK, sendPancake(pancakeBase+"prod", "prod", "alpha-store", buyer, privateKey))
	}
	assert.Equal(t, common.TopUpStatusSuccess, model.GetTopUpByTradeNo(pancakeOrder.TradeNo).Status)
	var account model.TenantUserAccount
	require.NoError(t, model.DB.Where("tenant_id = ? AND user_id = ?", alpha.ID, user.Id).First(&account).Error)
	assert.Equal(t, 111+10_000_000, account.Quota)
	account = model.TenantUserAccount{}
	require.NoError(t, model.DB.Where("tenant_id = ? AND user_id = ?", beta.ID, user.Id).First(&account).Error)
	assert.Equal(t, 222, account.Quota)
	var globalUser model.User
	require.NoError(t, model.DB.First(&globalUser, user.Id).Error)
	assert.Equal(t, 555, globalUser.Quota)
	// Options expose the bound callback URLs without leaking signing material.
	rec = doJSONRequest(t, engine, http.MethodGet, "/api/option/?tenant=alpha", auth, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "WaffoPancakeWebhookURL_prod")
	assert.Contains(t, rec.Body.String(), pancakeBase+"prod")
	assert.NotContains(t, rec.Body.String(), privateKey)

	// The legacy unbound order continues crediting the default wallet once.
	legacy := model.TopUp{TenantID: 0, UserId: user.Id, Amount: 1, Money: 1, TradeNo: "waffo-legacy", PaymentProvider: model.PaymentProviderWaffo, PaymentMethod: model.PaymentMethodWaffo, Status: common.TopUpStatusPending}
	require.NoError(t, legacy.Insert())
	legacyPayload, err := common.Marshal(map[string]any{"eventType": core.EventPayment, "result": core.PaymentNotificationResult{MerchantOrderID: legacy.TradeNo, OrderStatus: "PAY_SUCCESS"}})
	require.NoError(t, err)
	legacySignature, err := utils.Sign(string(legacyPayload), wrongPrivate)
	require.NoError(t, err)
	for range 2 {
		rec = doJSONRequest(t, engine, http.MethodPost, "/api/waffo/webhook", "", string(legacyPayload), [2]string{"X-SIGNATURE", legacySignature})
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, utils.Verify(rec.Body.String(), rec.Header().Get("X-SIGNATURE"), wrongPublic))
	}
	legacyPancake := model.TopUp{UserId: user.Id, Amount: 1, Money: 1, TradeNo: "pancake-legacy", PaymentProvider: model.PaymentProviderWaffoPancake, PaymentMethod: model.PaymentMethodWaffoPancake, Status: common.TopUpStatusPending}
	require.NoError(t, legacyPancake.Insert())
	pancakeOrder = &legacyPancake
	for range 2 {
		assert.Equal(t, http.StatusOK, sendPancake("/api/waffo-pancake/webhook/prod", "prod", "platform-store", buyer, privateKey))
	}
	globalUser = model.User{}
	require.NoError(t, model.DB.First(&globalUser, user.Id).Error)
	assert.Equal(t, 555+1_000_000, globalUser.Quota)
	// A tenant callback cannot claim an order with no merchant binding.
	unbound := model.TopUp{TenantID: alpha.ID, UserId: user.Id, Amount: 1, TradeNo: "waffo-unbound", PaymentProvider: model.PaymentProviderWaffo, Status: common.TopUpStatusPending}
	require.NoError(t, unbound.Insert())
	_, err = model.RechargeWaffoWithVerification(unbound.TradeNo, "", alpha.ID, waffoMerchant.ID, false)
	assert.ErrorIs(t, err, model.ErrPaymentMerchantMismatch)
	assert.ErrorIs(t, model.UpdatePendingTopUpStatusForScope(unbound.TradeNo, model.PaymentProviderWaffo, common.TopUpStatusFailed, alpha.ID, waffoMerchant.ID, false), model.ErrPaymentMerchantMismatch)
	assert.Equal(t, common.TopUpStatusPending, model.GetTopUpByTradeNo(unbound.TradeNo).Status)
	// Saving all Pancake fields is atomic, including a database write failure.
	require.NoError(t, model.DB.Callback().Create().Before("gorm:create").Register("test:pancake-save-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "tenant_options" {
			tx.AddError(fmt.Errorf("fixture write rejected"))
		}
	}))
	err = service.SaveWaffoPancakeConfigForTenant(context.Background(), alpha.ID, false, "changed", "new-key", "new-url", "changed-store", "changed-product")
	require.Error(t, err)
	require.NoError(t, model.DB.Callback().Create().Remove("test:pancake-save-failure"))
	settings, err := model.GetTenantWaffoPancakeSettings(alpha.ID, false)
	require.NoError(t, err)
	assert.Equal(t, "alpha-store", settings.StoreID)
	assert.Equal(t, privateKey, settings.PrivateKey)
	require.NoError(t, service.SaveWaffoPancakeConfigForTenant(context.Background(), alpha.ID, false, "changed", "", "new-url", "changed-store", "changed-product"))
	settings, err = model.GetTenantWaffoPancakeSettings(alpha.ID, false)
	require.NoError(t, err)
	assert.Equal(t, "changed-store", settings.StoreID)
	assert.Equal(t, privateKey, settings.PrivateKey)
	assert.False(t, strings.Contains(rec.Body.String(), "WaffoPancakePrivateKey"))
}
