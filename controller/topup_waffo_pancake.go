package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/thanhpk/randstr"
)

type waffoPancakeSessionCreatorFunc func(ctx context.Context, cfg model.WaffoPancakeMerchantConfig, params *service.WaffoPancakeCreateSessionParams) (*service.WaffoPancakeCheckoutSession, error)

type waffoPancakeWebhookVerifierFunc func(payload string, signatureHeader string, expectedStoreID string) (*service.WaffoPancakeWebhookEvent, error)

var waffoPancakeSessionCreator waffoPancakeSessionCreatorFunc = service.CreateWaffoPancakeCheckoutSessionForConfig
var waffoPancakeWebhookVerifier waffoPancakeWebhookVerifierFunc = service.VerifyWaffoPancakeWebhookForStore

// SetWaffoPancakeSessionCreatorForTest swaps waffoPancakeSessionCreator during tests and returns a cleanup callback.
func SetWaffoPancakeSessionCreatorForTest(fn waffoPancakeSessionCreatorFunc) func() {
	prev := waffoPancakeSessionCreator
	waffoPancakeSessionCreator = fn
	return func() {
		waffoPancakeSessionCreator = prev
	}
}

// SetWaffoPancakeWebhookVerifierForTest swaps waffoPancakeWebhookVerifier during tests and returns a cleanup callback.
func SetWaffoPancakeWebhookVerifierForTest(fn waffoPancakeWebhookVerifierFunc) func() {
	prev := waffoPancakeWebhookVerifier
	waffoPancakeWebhookVerifier = fn
	return func() {
		waffoPancakeWebhookVerifier = prev
	}
}

type WaffoPancakePayRequest struct {
	Amount int64 `json:"amount"`
}

func RequestWaffoPancakeAmount(c *gin.Context) {
	var req WaffoPancakePayRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}

	tenantID, isDefault := resolveCatalogTenant(c)
	pancakeSettings, err := model.GetTenantWaffoPancakeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment configuration error"))
		return
	}

	if req.Amount < int64(pancakeSettings.MinTopUp) {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": pancakeSettings.MinTopUp}))
		return
	}
	id := c.GetInt("id")
	if rejectInvalidTopUpQuotaForTenant(c, tenantID, isDefault, id, req.Amount) {
		return
	}

	group, err := resolveUserGroupForTopUp(c, id, tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}

	payMoney := getWaffoPancakePayMoneyForSettings(req.Amount, group, pancakeSettings)
	if payMoney <= 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": fmt.Sprintf("%.2f", payMoney)})
}

func getWaffoPancakePayMoney(amount int64, group string) float64 {
	settings, err := model.GetTenantWaffoPancakeSettings(0, true)
	if err != nil {
		return getWaffoPancakePayMoneyForSettings(amount, group, &model.TenantWaffoPancakeSettings{
			UnitPrice: setting.WaffoPancakeUnitPrice,
		})
	}
	return getWaffoPancakePayMoneyForSettings(amount, group, settings)
}

func getWaffoPancakePayMoneyForSettings(amount int64, group string, settings *model.TenantWaffoPancakeSettings) float64 {
	dAmount := decimal.NewFromInt(amount)
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		dAmount = dAmount.Div(decimal.NewFromFloat(common.QuotaPerUnit))
	}

	topupGroupRatio := settings.TopupGroupRatioFor(group)
	if topupGroupRatio == 0 {
		topupGroupRatio = 1
	}

	discount := 1.0
	if settings != nil {
		if ds, ok := settings.AmountDiscount[int(amount)]; ok && ds > 0 {
			discount = ds
		}
	}
	unitPrice := setting.WaffoPancakeUnitPrice
	if settings != nil {
		unitPrice = settings.UnitPrice
	}

	payMoney := dAmount.
		Mul(decimal.NewFromFloat(unitPrice)).
		Mul(decimal.NewFromFloat(topupGroupRatio)).
		Mul(decimal.NewFromFloat(discount))

	return payMoney.InexactFloat64()
}

func normalizeWaffoPancakeTopUpAmount(amount int64) int64 {
	if operation_setting.GetQuotaDisplayType() != operation_setting.QuotaDisplayTypeTokens {
		return amount
	}

	normalized := decimal.NewFromInt(amount).
		Div(decimal.NewFromFloat(common.QuotaPerUnit)).
		IntPart()
	if normalized < 1 {
		return 1
	}
	return normalized
}

func formatWaffoPancakeAmount(payMoney float64) string {
	return decimal.NewFromFloat(payMoney).StringFixed(2)
}

func getWaffoPancakeBuyerEmail(user *model.User) string {
	if user != nil && strings.TrimSpace(user.Email) != "" {
		return user.Email
	}
	return ""
}

// The admin config endpoints below accept typed-but-not-yet-saved creds in
// the body and fall back to persisted creds when the body is blank (see
// resolveWaffoPancakeAdminCreds). Only SaveWaffoPancake writes to OptionMap.

type saveWaffoPancakeRequest struct {
	MerchantID string `json:"merchant_id"`
	PrivateKey string `json:"private_key"`
	ReturnURL  string `json:"return_url"`
	StoreID    string `json:"store_id"`
	ProductID  string `json:"product_id"`
}

type createWaffoPancakePairRequest struct {
	MerchantID string `json:"merchant_id"`
	PrivateKey string `json:"private_key"`
	ReturnURL  string `json:"return_url"`
}

// SaveWaffoPancake atomically persists all five operator-controlled fields.
// Catalog / pair endpoints are transient — only this one writes tenant options.
func SaveWaffoPancake(c *gin.Context) {
	var req saveWaffoPancakeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	tenantID, isDefault := resolveCatalogTenant(c)
	if err := service.SaveWaffoPancakeConfigForTenant(
		c.Request.Context(),
		tenantID,
		isDefault,
		req.MerchantID,
		req.PrivateKey,
		req.ReturnURL,
		req.StoreID,
		req.ProductID,
	); err != nil {
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake failed to save config tenant_id=%d store_id=%q product_id=%q error=%q",
			tenantID, req.StoreID, req.ProductID, err.Error(),
		))
		paymentError(c, common.NewMessage("Failed to save configuration"))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"product_id": strings.TrimSpace(req.ProductID),
			"store_id":   strings.TrimSpace(req.StoreID),
		},
	})
}

// resolveWaffoPancakeAdminCreds prefers body creds (typed-but-not-yet-saved
// values, for verification) and falls back to persisted creds when the body
// is blank (so returning admins don't have to re-paste the private key,
// which is stripped from GET /api/option/).
func resolveWaffoPancakeAdminCreds(bodyMerchantID, bodyPrivateKey string) (string, string) {
	return resolveWaffoPancakeAdminCredsForTenant(nil, bodyMerchantID, bodyPrivateKey)
}

func resolveWaffoPancakeAdminCredsForTenant(c *gin.Context, bodyMerchantID, bodyPrivateKey string) (string, string) {
	m := strings.TrimSpace(bodyMerchantID)
	k := strings.TrimSpace(bodyPrivateKey)
	if m != "" || k != "" {
		return m, k
	}
	if c == nil {
		return setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey
	}
	tenantID, isDefault := resolveCatalogTenant(c)
	settings, err := model.GetTenantWaffoPancakeSettings(tenantID, isDefault)
	if err != nil {
		return "", ""
	}
	return settings.MerchantID, settings.PrivateKey
}

// CreateWaffoPancakePair mints a Store + OnetimeProduct pair in one round-
// trip. Surfaces an orphan-store flag when the product half fails so the
// frontend can preselect / retry without losing context.
func CreateWaffoPancakePair(c *gin.Context) {
	var req createWaffoPancakePairRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			paymentError(c, common.NewMessage("Invalid parameters"))
			return
		}
	}
	merchantID, privateKey := resolveWaffoPancakeAdminCredsForTenant(c, req.MerchantID, req.PrivateKey)
	if merchantID == "" || privateKey == "" {
		paymentError(c, common.NewMessage("Waffo Pancake credentials are not configured"))
		return
	}
	result, err := service.CreateWaffoPancakePrimaryPair(
		c.Request.Context(), merchantID, privateKey, req.ReturnURL,
	)
	if err != nil {
		orphan := result != nil && result.OrphanStore
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake failed to create store and product orphan_store=%t store_id=%q error=%q",
			orphan, func() string {
				if result == nil {
					return ""
				}
				return result.StoreID
			}(), err.Error(),
		))
		data := gin.H{"error": err.Error()}
		if orphan {
			data["store_id"] = result.StoreID
			data["store_name"] = result.StoreName
			data["orphan_store"] = true
		}
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": data})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"store_id":     result.StoreID,
			"store_name":   result.StoreName,
			"product_id":   result.ProductID,
			"product_name": result.ProductName,
		},
	})
}

// ListWaffoPancakeCatalog returns the merchant's Stores + OnetimeProducts.
// Doubles as a credential probe (a successful 200 proves the resolved creds
// authenticate). See resolveWaffoPancakeAdminCredsForTenant for credential resolution.
func ListWaffoPancakeCatalog(c *gin.Context) {
	// Missing query creds mean "use persisted creds".
	merchantID, privateKey := resolveWaffoPancakeAdminCredsForTenant(
		c,
		strings.TrimSpace(c.Query("merchant_id")),
		strings.TrimSpace(c.Query("private_key")),
	)
	if merchantID == "" || privateKey == "" {
		paymentError(c, common.NewMessage("Waffo Pancake credentials are not configured"))
		return
	}
	catalog, err := waffoPancakeCatalogLister(c.Request.Context(), merchantID, privateKey)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake failed to fetch store and product catalog error=%q", err.Error(),
		))
		paymentError(c, common.NewMessage("Failed to fetch the catalog"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "success", "data": catalog})
}

type createWaffoPancakeSubscriptionProductRequest struct {
	Name   string `json:"name"`
	Amount string `json:"amount"`
}

// CreateWaffoPancakeSubscriptionProduct mints an OnetimeProduct (not
// SubscriptionProduct — see service.CreateWaffoPancakeProductForPlan)
// sized to a plan's `name` + `amount`, using persisted Pancake credentials
// + StoreID. Reads from the form, not the plan row, so newly-typed unsaved
// plans can mint a product too.
var (
	waffoPancakePlanProductCreator = service.CreateWaffoPancakeProductForPlan
	waffoPancakeCatalogLister      = service.ListWaffoPancakeCatalog
)

func CreateWaffoPancakeSubscriptionProduct(c *gin.Context) {
	var req createWaffoPancakeSubscriptionProductRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			paymentError(c, common.NewMessage("Invalid parameters"))
			return
		}
	}
	if strings.TrimSpace(req.Name) == "" {
		paymentError(c, common.NewMessage("Plan name cannot be empty"))
		return
	}
	if strings.TrimSpace(req.Amount) == "" {
		paymentError(c, common.NewMessage("Plan price cannot be empty"))
		return
	}
	tenantID, isDefault := resolveCatalogTenant(c)
	pancakeSettings, err := model.GetTenantWaffoPancakeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Waffo Pancake is not fully configured. Complete the gateway binding in payment settings first."))
		return
	}
	merchantID := strings.TrimSpace(pancakeSettings.MerchantID)
	privateKey := strings.TrimSpace(pancakeSettings.PrivateKey)
	storeID := strings.TrimSpace(pancakeSettings.StoreID)
	if merchantID == "" || privateKey == "" || storeID == "" {
		paymentError(c, common.NewMessage("Waffo Pancake is not fully configured. Complete the gateway binding in payment settings first."))
		return
	}
	returnURL := strings.TrimSpace(pancakeSettings.ReturnURL)
	if returnURL == "" && !isDefault {
		returnURL = tenantPaymentReturnPath(c, "/wallet")
	}
	productID, err := waffoPancakePlanProductCreator(
		c.Request.Context(),
		merchantID,
		privateKey,
		storeID,
		req.Name,
		req.Amount,
		returnURL,
	)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake failed to create plan product tenant_id=%d store_id=%q name=%q amount=%q error=%q",
			tenantID, storeID, req.Name, req.Amount, err.Error(),
		))
		paymentError(c, common.NewMessage("Failed to create the plan product"))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"product_id":   productID,
			"product_name": req.Name,
			"store_id":     storeID,
		},
	})
}

// ListWaffoPancakeSubscriptionProductOptions returns the OnetimeProducts
// in the saved Pancake store, for the subscription-plan dropdown. The name
// reflects new-api's plan concept; under the hood it's still OnetimeProducts.
func ListWaffoPancakeSubscriptionProductOptions(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	pancakeSettings, err := model.GetTenantWaffoPancakeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Waffo Pancake is not fully configured. Complete the gateway binding in payment settings first."))
		return
	}
	merchantID := strings.TrimSpace(pancakeSettings.MerchantID)
	privateKey := strings.TrimSpace(pancakeSettings.PrivateKey)
	storeID := strings.TrimSpace(pancakeSettings.StoreID)
	if merchantID == "" || privateKey == "" || storeID == "" {
		paymentError(c, common.NewMessage("Waffo Pancake is not fully configured. Complete the gateway binding in payment settings first."))
		return
	}
	catalog, err := waffoPancakeCatalogLister(c.Request.Context(), merchantID, privateKey)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake failed to fetch subscription product list tenant_id=%d store_id=%q error=%q", tenantID, storeID, err.Error(),
		))
		paymentError(c, common.NewMessage("Failed to fetch the product list"))
		return
	}
	products := []service.WaffoPancakeCatalogProduct{}
	for _, store := range catalog.Stores {
		if store.ID == storeID {
			products = store.OnetimeProducts
			break
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"store_id": storeID,
			"products": products,
		},
	})
}

func getWaffoPancakeBuyerIdentity(user *model.User) string {
	if user == nil {
		return ""
	}
	return service.WaffoPancakeBuyerIdentityFromUserID(user.Id)
}

func RequestWaffoPancakePay(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	pancakeSettings, err := model.GetTenantWaffoPancakeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment configuration error"))
		return
	}
	if !pancakeSettings.IsTopUpEnabled(operation_setting.IsPaymentComplianceConfirmed()) {
		paymentError(c, common.NewMessage("Waffo Pancake configuration is incomplete"))
		return
	}

	var req WaffoPancakePayRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	if req.Amount < int64(pancakeSettings.MinTopUp) {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": pancakeSettings.MinTopUp}))
		return
	}
	id := c.GetInt("id")
	if rejectInvalidTopUpQuotaForTenant(c, tenantID, isDefault, id, req.Amount) {
		return
	}

	user, err := model.GetUserById(id, false)
	if err != nil || user == nil {
		paymentError(c, common.NewMessage("User does not exist"))
		return
	}

	group, err := resolveUserGroupForTopUp(c, id, tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}

	payMoney := getWaffoPancakePayMoneyForSettings(req.Amount, group, pancakeSettings)
	if payMoney < 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}

	var merchantID int
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalWaffoPancakeMerchantConfig(pancakeSettings.WaffoPancakeMerchantConfig)
		if marshalErr != nil {
			paymentError(c, common.NewMessage("Waffo Pancake configuration is incomplete"))
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderWaffoPancake, model.MerchantEnvLive, cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
	}

	tradeNo := fmt.Sprintf("WAFFO_PANCAKE-%d-%d-%s", id, time.Now().UnixMilli(), randstr.String(6))
	topUp := &model.TopUp{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            id,
		Amount:            normalizeWaffoPancakeTopUpAmount(req.Amount),
		Money:             payMoney,
		TradeNo:           tradeNo,
		PaymentMethod:     model.PaymentMethodWaffoPancake,
		PaymentProvider:   model.PaymentProviderWaffoPancake,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	if err := topUp.Insert(); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo Pancake failed to create top-up order tenant_id=%d user_id=%d trade_no=%s amount=%d error=%q", tenantID, id, tradeNo, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}

	expiresInSeconds := 45 * 60
	session, err := waffoPancakeSessionCreator(c.Request.Context(), pancakeSettings.WaffoPancakeMerchantConfig, &service.WaffoPancakeCreateSessionParams{
		ProductID:     pancakeSettings.ProductID,
		BuyerIdentity: getWaffoPancakeBuyerIdentity(user),
		PriceSnapshot: &service.WaffoPancakePriceSnapshot{
			Amount:      formatWaffoPancakeAmount(payMoney),
			TaxCategory: "saas",
		},
		BuyerEmail:              getWaffoPancakeBuyerEmail(user),
		ExpiresInSeconds:        &expiresInSeconds,
		OrderMerchantExternalID: tradeNo,
	})
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo Pancake failed to create checkout session tenant_id=%d user_id=%d trade_no=%s error=%q", tenantID, id, tradeNo, err.Error()))
		topUp.Status = common.TopUpStatusFailed
		_ = topUp.Update()
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}
	logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake top-up order created tenant_id=%d merchant_id=%d user_id=%d trade_no=%s session_id=%s amount=%d money=%.2f", tenantID, merchantID, id, tradeNo, session.SessionID, req.Amount, payMoney))

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"checkout_url":     session.CheckoutURL,
			"session_id":       session.SessionID,
			"expires_at":       session.ExpiresAt,
			"order_id":         tradeNo,
			"token":            session.Token,
			"token_expires_at": session.TokenExpiresAt,
		},
	})
}

func resolveLegacyWaffoPancakeFallbackConfig(bodyBytes []byte) (model.WaffoPancakeMerchantConfig, int, bool) {
	var envelope struct {
		Data struct {
			OrderMerchantExternalID string `json:"orderMerchantExternalId"`
		} `json:"data"`
	}
	if err := common.Unmarshal(bodyBytes, &envelope); err != nil {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	tradeNo := strings.TrimSpace(envelope.Data.OrderMerchantExternalID)
	if tradeNo == "" || model.DB == nil {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	var orderTenantID int
	var orderMerchantID int
	var orderProvider string
	if topUp := model.GetTopUpByTradeNo(tradeNo); topUp != nil {
		orderTenantID = topUp.TenantID
		orderMerchantID = topUp.PaymentMerchantID
		orderProvider = topUp.PaymentProvider
	} else if subOrder := model.GetSubscriptionOrderByTradeNo(tradeNo); subOrder != nil {
		orderTenantID = subOrder.TenantID
		orderMerchantID = subOrder.PaymentMerchantID
		orderProvider = subOrder.PaymentProvider
	} else {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	if orderMerchantID <= 0 || orderProvider != model.PaymentProviderWaffoPancake {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	defaultID, _ := model.ResolveTenantFilterTarget(model.DB, 0)
	if orderTenantID > 0 && orderTenantID != defaultID {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	merchant, err := model.GetTenantPaymentMerchantByID(orderMerchantID)
	if err != nil || merchant.Provider != model.PaymentProviderWaffoPancake {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	if merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	cfg, err := model.ParseWaffoPancakeMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.StoreID) == "" {
		return model.WaffoPancakeMerchantConfig{}, 0, false
	}
	return cfg, merchant.ID, true
}

func handleTenantWaffoPancakeWebhook(c *gin.Context, merchant *model.TenantPaymentMerchant, expectedEnv string) {
	if expectedEnv != "test" && expectedEnv != "prod" {
		c.String(http.StatusNotFound, "unknown env")
		return
	}
	cfg, err := model.ParseWaffoPancakeMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.StoreID) == "" {
		logger.LogWarn(c.Request.Context(), common.LogText("Tenant Waffo Pancake webhook invalid merchant config merchant_id=%d tenant_id=%d", merchant.ID, merchant.TenantID))
		c.String(http.StatusForbidden, "invalid merchant")
		return
	}
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Tenant Waffo Pancake webhook failed to read body merchant_id=%d error=%q", merchant.ID, err.Error()))
		c.String(http.StatusBadRequest, "bad request")
		return
	}
	signature := c.GetHeader("X-Waffo-Signature")
	event, err := waffoPancakeWebhookVerifier(string(bodyBytes), signature, cfg.StoreID)
	if err != nil {
		logger.LogWarn(c.Request.Context(), common.LogText("Tenant Waffo Pancake webhook verification failed merchant_id=%d tenant_id=%d client_ip=%s error=%q", merchant.ID, merchant.TenantID, c.ClientIP(), err.Error()))
		c.String(http.StatusUnauthorized, "invalid signature")
		return
	}
	processWaffoPancakeWebhookEvent(c, event, expectedEnv, bodyBytes, merchant.TenantID, merchant.ID, false)
}

func WaffoPancakeWebhook(c *gin.Context) {
	if !isWaffoPancakeWebhookEnabled() {
		logger.LogWarn(c.Request.Context(), common.LogText("Waffo Pancake webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		c.String(http.StatusForbidden, "webhook disabled")
		return
	}

	// :env splits test vs prod traffic at the routing layer — operator
	// registers each URL in the matching webhook slot in Pancake's dashboard.
	// We then enforce event.mode == expectedEnv to catch mis-registrations.
	expectedEnv := strings.TrimSpace(c.Param("env"))
	if expectedEnv != "test" && expectedEnv != "prod" {
		logger.LogWarn(c.Request.Context(), common.LogText(
			"Waffo Pancake webhook invalid env path segment env=%q path=%q client_ip=%s",
			expectedEnv, c.Request.RequestURI, c.ClientIP(),
		))
		c.String(http.StatusNotFound, "unknown env")
		return
	}

	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo Pancake webhook failed to read request body path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.String(http.StatusBadRequest, "bad request")
		return
	}

	signature := c.GetHeader("X-Waffo-Signature")
	logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake webhook received request path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, string(bodyBytes)))

	var verifiedMerchantID int
	event, err := waffoPancakeWebhookVerifier(string(bodyBytes), signature, setting.WaffoPancakeStoreID)
	if err != nil && errors.Is(err, service.ErrWaffoPancakeStoreMismatch) {
		if fallbackCfg, fallbackMerchantID, ok := resolveLegacyWaffoPancakeFallbackConfig(bodyBytes); ok {
			if fallbackEvt, fallbackErr := waffoPancakeWebhookVerifier(string(bodyBytes), signature, fallbackCfg.StoreID); fallbackErr == nil {
				event = fallbackEvt
				err = nil
				verifiedMerchantID = fallbackMerchantID
			}
		}
	}
	if err != nil {
		logger.LogWarn(c.Request.Context(), common.LogText("Waffo Pancake webhook signature verification failed path=%q client_ip=%s signature=%q body=%q error=%q", c.Request.RequestURI, c.ClientIP(), signature, string(bodyBytes), err.Error()))
		c.String(http.StatusUnauthorized, "invalid signature")
		return
	}

	processWaffoPancakeWebhookEvent(c, event, expectedEnv, bodyBytes, 0, verifiedMerchantID, true)
}

func processWaffoPancakeWebhookEvent(c *gin.Context, event *service.WaffoPancakeWebhookEvent, expectedEnv string, bodyBytes []byte, expectedTenantID int, expectedMerchantID int, legacyCallback bool) {
	if !strings.EqualFold(strings.TrimSpace(event.Mode), expectedEnv) {
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake webhook env mismatch expected=%q actual_mode=%q event_id=%s order_id=%s client_ip=%s",
			expectedEnv, event.Mode, event.ID, event.Data.OrderID, c.ClientIP(),
		))
		c.String(http.StatusOK, "OK")
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake webhook signature verified tenant_id=%d merchant_id=%d event_type=%s event_id=%s order_id=%s client_ip=%s", expectedTenantID, expectedMerchantID, event.NormalizedEventType(), event.ID, event.Data.OrderID, c.ClientIP()))
	if event.NormalizedEventType() != "order.completed" {
		c.String(http.StatusOK, "OK")
		return
	}

	// Dispatch by trade_no prefix. OrderMerchantExternalID = our trade_no;
	// OrderID is Pancake's internal ORD_* (logs only).
	rawTradeNo := strings.TrimSpace(event.Data.OrderMerchantExternalID)
	isSubscription := strings.HasPrefix(rawTradeNo, "WAFFO_PANCAKE_SUB-")

	if isSubscription {
		tradeNo, err := service.ResolveWaffoPancakeSubscriptionTradeNoForScope(event, expectedTenantID, expectedMerchantID, legacyCallback)
		if err != nil {
			logger.LogError(c.Request.Context(), common.LogText(
				"Waffo Pancake webhook failed to resolve subscription order event_id=%s order_id=%s buyer_identity=%q client_ip=%s error=%q",
				event.ID, event.Data.OrderID, event.Data.MerchantProvidedBuyerIdentity, c.ClientIP(), err.Error(),
			))
			c.String(http.StatusOK, "OK")
			return
		}
		LockOrder(tradeNo)
		defer UnlockOrder(tradeNo)
		if err := model.CompleteSubscriptionOrderForScope(tradeNo, string(bodyBytes), model.PaymentProviderWaffoPancake, "", expectedTenantID, expectedMerchantID, legacyCallback); err != nil {
			if errors.Is(err, model.ErrPaymentTenantMismatch) ||
				errors.Is(err, model.ErrPaymentMerchantMismatch) ||
				errors.Is(err, model.ErrSubscriptionOrderStatusInvalid) {
				logger.LogWarn(c.Request.Context(), common.LogText("Waffo Pancake subscription rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", tradeNo, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
				c.String(http.StatusOK, "OK")
				return
			}
			logger.LogError(c.Request.Context(), common.LogText("Waffo Pancake subscription completion failed trade_no=%s event_id=%s order_id=%s client_ip=%s error=%q", tradeNo, event.ID, event.Data.OrderID, c.ClientIP(), err.Error()))
			c.String(http.StatusInternalServerError, "retry")
			return
		}
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake subscription completed tenant_id=%d trade_no=%s event_id=%s order_id=%s client_ip=%s", expectedTenantID, tradeNo, event.ID, event.Data.OrderID, c.ClientIP()))
		c.String(http.StatusOK, "OK")
		return
	}

	tradeNo, err := service.ResolveWaffoPancakeTradeNoForScope(event, expectedTenantID, expectedMerchantID, legacyCallback)
	if err != nil {
		// LogError (not LogWarn): covers order-not-found, tenant/merchant mismatch,
		// and buyer-identity mismatch — return 200 OK so Pancake doesn't retry.
		logger.LogError(c.Request.Context(), common.LogText(
			"Waffo Pancake webhook failed to resolve order event_id=%s order_id=%s buyer_identity=%q client_ip=%s error=%q",
			event.ID, event.Data.OrderID, event.Data.MerchantProvidedBuyerIdentity, c.ClientIP(), err.Error(),
		))
		c.String(http.StatusOK, "OK")
		return
	}

	LockOrder(tradeNo)
	defer UnlockOrder(tradeNo)

	alreadyDone, err := model.RechargeWaffoPancakeWithVerification(tradeNo, c.ClientIP(), expectedTenantID, expectedMerchantID, legacyCallback)
	if err != nil {
		if errors.Is(err, model.ErrPaymentTenantMismatch) ||
			errors.Is(err, model.ErrPaymentMerchantMismatch) ||
			errors.Is(err, model.ErrTopUpStatusInvalid) {
			logger.LogWarn(c.Request.Context(), common.LogText("Waffo Pancake top-up rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", tradeNo, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
			c.String(http.StatusOK, "OK")
			return
		}
		logger.LogError(c.Request.Context(), common.LogText("Waffo Pancake top-up processing failed trade_no=%s event_id=%s order_id=%s client_ip=%s error=%q", tradeNo, event.ID, event.Data.OrderID, c.ClientIP(), err.Error()))
		c.String(http.StatusInternalServerError, "retry")
		return
	}
	if alreadyDone {
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake duplicate webhook ignored trade_no=%s event_id=%s order_id=%s client_ip=%s", tradeNo, event.ID, event.Data.OrderID, c.ClientIP()))
		c.String(http.StatusOK, "OK")
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Waffo Pancake top-up succeeded tenant_id=%d trade_no=%s event_id=%s order_id=%s client_ip=%s", expectedTenantID, tradeNo, event.ID, event.Data.OrderID, c.ClientIP()))
	c.String(http.StatusOK, "OK")
}
