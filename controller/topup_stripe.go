package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v81"
	"github.com/stripe/stripe-go/v81/checkout/session"
	"github.com/stripe/stripe-go/v81/webhook"
	"github.com/thanhpk/randstr"
)

var stripeAdaptor = &StripeAdaptor{}

var stripeSessionCreator = func(apiSecret string, params *stripe.CheckoutSessionParams) (string, error) {
	client := &session.Client{
		B:   stripe.GetBackend(stripe.APIBackend),
		Key: apiSecret,
	}
	result, err := client.New(params)
	if err != nil {
		return "", err
	}
	return result.URL, nil
}

// SetStripeSessionCreatorForTest swaps stripeSessionCreator during tests and returns a cleanup callback.
func SetStripeSessionCreatorForTest(fn func(apiSecret string, params *stripe.CheckoutSessionParams) (string, error)) func() {
	prev := stripeSessionCreator
	stripeSessionCreator = fn
	return func() {
		stripeSessionCreator = prev
	}
}

// StripePayRequest represents a payment request for Stripe checkout.
type StripePayRequest struct {
	// Amount is the quantity of units to purchase.
	Amount int64 `json:"amount"`
	// PaymentMethod specifies the payment method (e.g., "stripe").
	PaymentMethod string `json:"payment_method"`
	// SuccessURL is the optional custom URL to redirect after successful payment.
	// If empty, defaults to the server's console log page.
	SuccessURL string `json:"success_url,omitempty"`
	// CancelURL is the optional custom URL to redirect when payment is canceled.
	// If empty, defaults to the server's console topup page.
	CancelURL string `json:"cancel_url,omitempty"`
}

type StripeAdaptor struct {
}

func (*StripeAdaptor) RequestAmount(c *gin.Context, req *StripePayRequest) {
	tenantID, isDefault := resolveCatalogTenant(c)
	stripeSettings, err := model.GetTenantStripeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
		return
	}
	minTopup := getStripeMinTopupForSettings(stripeSettings)
	if req.Amount < minTopup {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": minTopup}))
		return
	}
	if req.Amount > 10000 {
		paymentError(c, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": 10000}))
		return
	}
	id := c.GetInt("id")
	group, err := resolveUserGroupForTopUp(c, id, tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}
	creditedQuota := getStripeCreditedQuotaForSettings(req.Amount, group, stripeSettings)
	if rejectInvalidCreditedQuotaForTenant(c, tenantID, isDefault, id, creditedQuota) {
		return
	}
	payMoney := getStripePayMoneyForSettings(float64(req.Amount), group, stripeSettings)
	if payMoney <= 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "success", "data": strconv.FormatFloat(payMoney, 'f', 2, 64)})
}

func (*StripeAdaptor) RequestPay(c *gin.Context, req *StripePayRequest) {
	if req.PaymentMethod != model.PaymentMethodStripe {
		paymentError(c, common.NewMessage("Unsupported payment channel"))
		return
	}
	tenantID, isDefault := resolveCatalogTenant(c)
	stripeSettings, err := model.GetTenantStripeSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
		return
	}
	minTopup := getStripeMinTopupForSettings(stripeSettings)
	if req.Amount < minTopup {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": minTopup}), gin.H{"data": 10})
		return
	}
	if req.Amount > 10000 {
		common.ApiErrorStatus(c, http.StatusOK, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": 10000}), gin.H{"data": 10})
		return
	}

	if req.SuccessURL != "" && common.ValidateRedirectURL(req.SuccessURL) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Payment success redirect URL is not in the trusted domain list"), gin.H{"data": ""})
		return
	}

	if req.CancelURL != "" && common.ValidateRedirectURL(req.CancelURL) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Payment cancel redirect URL is not in the trusted domain list"), gin.H{"data": ""})
		return
	}

	id := c.GetInt("id")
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
	chargedMoney := getChargedAmountForSettings(float64(req.Amount), group, stripeSettings)
	if rejectInvalidCreditedQuotaForTenant(c, tenantID, isDefault, id,
		decimal.NewFromFloat(chargedMoney).Mul(decimal.NewFromFloat(common.QuotaPerUnit)),
	) {
		return
	}

	var merchantID int
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalStripeMerchantConfig(stripeSettings.StripeMerchantConfig)
		if marshalErr != nil {
			paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderStripe, model.MerchantEnvLive, cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
	}

	reference := fmt.Sprintf("new-api-ref-%d-%d-%s", user.Id, time.Now().UnixMilli(), randstr.String(4))
	referenceId := "ref_" + common.Sha1([]byte(reference))

	stripeCustomer := ""
	if isDefault {
		stripeCustomer = user.StripeCustomer
	}
	successURL := req.SuccessURL
	if successURL == "" {
		successURL = tenantPaymentReturnPath(c, "/usage-logs")
	}
	cancelURL := req.CancelURL
	if cancelURL == "" {
		cancelURL = tenantPaymentReturnPath(c, "/wallet")
	}
	payLink, err := genStripeLinkForConfig(stripeSettings, referenceId, stripeCustomer, user.Email, req.Amount, successURL, cancelURL)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create Checkout Session tenant_id=%d user_id=%d trade_no=%s amount=%d error=%q", tenantID, id, referenceId, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	topUp := &model.TopUp{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            id,
		Amount:            req.Amount,
		Money:             chargedMoney,
		TradeNo:           referenceId,
		PaymentMethod:     model.PaymentMethodStripe,
		PaymentProvider:   model.PaymentProviderStripe,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	err = topUp.Insert()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create top-up order tenant_id=%d user_id=%d trade_no=%s amount=%d error=%q", tenantID, id, referenceId, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}
	logger.LogInfo(c.Request.Context(), common.LogText("Stripe top-up order created tenant_id=%d merchant_id=%d user_id=%d trade_no=%s amount=%d money=%.2f", tenantID, merchantID, id, referenceId, req.Amount, chargedMoney))
	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"pay_link": payLink,
		},
	})
}

func RequestStripeAmount(c *gin.Context) {
	var req StripePayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	stripeAdaptor.RequestAmount(c, &req)
}

func RequestStripePay(c *gin.Context) {
	var req StripePayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	stripeAdaptor.RequestPay(c, &req)
}

func extractStripeReferenceFromPayload(payload []byte) string {
	var envelope struct {
		Data struct {
			Object struct {
				ClientReferenceID string `json:"client_reference_id"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := common.Unmarshal(payload, &envelope); err != nil {
		return ""
	}
	return strings.TrimSpace(envelope.Data.Object.ClientReferenceID)
}

func resolveLegacyStripeFallbackSecret(payload []byte) (string, int) {
	refID := extractStripeReferenceFromPayload(payload)
	if refID == "" || model.DB == nil {
		return "", 0
	}
	var orderTenantID int
	var orderMerchantID int
	var orderProvider string
	if topUp := model.GetTopUpByTradeNo(refID); topUp != nil {
		orderTenantID = topUp.TenantID
		orderMerchantID = topUp.PaymentMerchantID
		orderProvider = topUp.PaymentProvider
	} else if subOrder := model.GetSubscriptionOrderByTradeNo(refID); subOrder != nil {
		orderTenantID = subOrder.TenantID
		orderMerchantID = subOrder.PaymentMerchantID
		orderProvider = subOrder.PaymentProvider
	} else {
		return "", 0
	}
	if orderMerchantID <= 0 || orderProvider != model.PaymentProviderStripe {
		return "", 0
	}
	defaultID, isDefault := model.ResolveTenantFilterTarget(model.DB, orderTenantID)
	if !isDefault && !(orderTenantID == 0 || (defaultID > 0 && orderTenantID == defaultID)) {
		return "", 0
	}
	if orderTenantID > 0 && defaultID > 0 && orderTenantID != defaultID {
		return "", 0
	}
	merchant, err := model.GetTenantPaymentMerchantByID(orderMerchantID)
	if err != nil || merchant.Provider != model.PaymentProviderStripe {
		return "", 0
	}
	if merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated {
		return "", 0
	}
	cfg, err := model.ParseStripeMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.WebhookSecret) == "" {
		return "", 0
	}
	return cfg.WebhookSecret, merchant.ID
}

func handleTenantStripeWebhook(c *gin.Context, merchant *model.TenantPaymentMerchant) {
	ctx := c.Request.Context()
	cfg, err := model.ParseStripeMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.WebhookSecret) == "" {
		logger.LogWarn(ctx, common.LogText("Tenant Stripe webhook invalid merchant config merchant_id=%d tenant_id=%d", merchant.ID, merchant.TenantID))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	payload, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Tenant Stripe webhook failed to read request body merchant_id=%d error=%q", merchant.ID, err.Error()))
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	signature := c.GetHeader("Stripe-Signature")
	event, err := webhook.ConstructEventWithOptions(payload, signature, cfg.WebhookSecret, webhook.ConstructEventOptions{
		IgnoreAPIVersionMismatch: true,
	})
	if err != nil {
		logger.LogWarn(ctx, common.LogText("Tenant Stripe webhook signature verification failed merchant_id=%d tenant_id=%d client_ip=%s error=%q", merchant.ID, merchant.TenantID, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	status := processStripeWebhookEvent(ctx, event, c.ClientIP(), merchant.TenantID, merchant.ID, false)
	c.Status(status)
}

func StripeWebhook(c *gin.Context) {
	ctx := c.Request.Context()
	if !isStripeWebhookEnabled() {
		logger.LogWarn(ctx, common.LogText("Stripe webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	payload, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Stripe webhook failed to read request body path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}

	signature := c.GetHeader("Stripe-Signature")
	logger.LogInfo(ctx, common.LogText("Stripe webhook received request path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
	var verifiedMerchantID int
	event, err := webhook.ConstructEventWithOptions(payload, signature, setting.StripeWebhookSecret, webhook.ConstructEventOptions{
		IgnoreAPIVersionMismatch: true,
	})
	if err != nil {
		if fallbackSecret, fallbackMerchantID := resolveLegacyStripeFallbackSecret(payload); fallbackSecret != "" {
			if fallbackEvent, fallbackErr := webhook.ConstructEventWithOptions(payload, signature, fallbackSecret, webhook.ConstructEventOptions{
				IgnoreAPIVersionMismatch: true,
			}); fallbackErr == nil {
				event = fallbackEvent
				err = nil
				verifiedMerchantID = fallbackMerchantID
			}
		}
	}

	if err != nil {
		logger.LogWarn(ctx, common.LogText("Stripe webhook signature verification failed path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	callerIp := c.ClientIP()
	logger.LogInfo(ctx, common.LogText("Stripe webhook signature verified event_type=%s client_ip=%s path=%q", string(event.Type), callerIp, c.Request.RequestURI))
	status := processStripeWebhookEvent(ctx, event, callerIp, 0, verifiedMerchantID, true)
	c.Status(status)
}

func processStripeWebhookEvent(ctx context.Context, event stripe.Event, callerIp string, expectedTenantID int, expectedMerchantID int, legacyCallback bool) int {
	switch event.Type {
	case stripe.EventTypeCheckoutSessionCompleted:
		return sessionCompletedForScope(ctx, event, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
	case stripe.EventTypeCheckoutSessionExpired:
		return sessionExpiredForScope(ctx, event, expectedTenantID, expectedMerchantID, legacyCallback)
	case stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded:
		return sessionAsyncPaymentSucceededForScope(ctx, event, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
	case stripe.EventTypeCheckoutSessionAsyncPaymentFailed:
		return sessionAsyncPaymentFailedForScope(ctx, event, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
	default:
		logger.LogInfo(ctx, common.LogText("Stripe webhook ignored event event_type=%s client_ip=%s", string(event.Type), callerIp))
		return http.StatusOK
	}
}

func sessionCompletedForScope(ctx context.Context, event stripe.Event, callerIp string, expectedTenantID, expectedMerchantID int, legacyCallback bool) int {
	customerId := event.GetObjectValue("customer")
	referenceId := event.GetObjectValue("client_reference_id")
	status := event.GetObjectValue("status")
	if "complete" != status {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.completed has unexpected status, ignored trade_no=%s status=%s client_ip=%s", referenceId, status, callerIp))
		return http.StatusOK
	}

	paymentStatus := event.GetObjectValue("payment_status")
	if paymentStatus != "paid" {
		logger.LogInfo(ctx, common.LogText("Stripe Checkout payment not completed, waiting for async result trade_no=%s payment_status=%s client_ip=%s", referenceId, paymentStatus, callerIp))
		return http.StatusOK
	}

	return fulfillOrderForScope(ctx, event, referenceId, customerId, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
}

func sessionAsyncPaymentSucceededForScope(ctx context.Context, event stripe.Event, callerIp string, expectedTenantID, expectedMerchantID int, legacyCallback bool) int {
	customerId := event.GetObjectValue("customer")
	referenceId := event.GetObjectValue("client_reference_id")
	logger.LogInfo(ctx, common.LogText("Stripe async payment succeeded trade_no=%s client_ip=%s", referenceId, callerIp))
	return fulfillOrderForScope(ctx, event, referenceId, customerId, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
}

func sessionAsyncPaymentFailedForScope(ctx context.Context, event stripe.Event, callerIp string, expectedTenantID, expectedMerchantID int, legacyCallback bool) int {
	referenceId := event.GetObjectValue("client_reference_id")
	logger.LogWarn(ctx, common.LogText("Stripe async payment failed trade_no=%s client_ip=%s", referenceId, callerIp))

	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe async payment failed event missing order number client_ip=%s", callerIp))
		return http.StatusOK
	}

	LockOrder(referenceId)
	defer UnlockOrder(referenceId)

	err := model.UpdatePendingTopUpStatusForScope(referenceId, model.PaymentProviderStripe, common.TopUpStatusFailed, expectedTenantID, expectedMerchantID, legacyCallback)
	if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
		return http.StatusForbidden
	}
	if err != nil {
		logger.LogWarn(ctx, common.LogText("Stripe async payment failed ignored trade_no=%s client_ip=%s reason=%q", referenceId, callerIp, err.Error()))
		return http.StatusOK
	}
	logger.LogInfo(ctx, common.LogText("Stripe top-up order marked as failed trade_no=%s client_ip=%s", referenceId, callerIp))
	return http.StatusOK
}

// fulfillOrderForScope is the shared logic for crediting quota after payment is confirmed.
func fulfillOrderForScope(ctx context.Context, event stripe.Event, referenceId string, customerId string, callerIp string, expectedTenantID int, expectedMerchantID int, legacyCallback bool) int {
	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe order completion missing order number client_ip=%s", callerIp))
		return http.StatusOK
	}

	LockOrder(referenceId)
	defer UnlockOrder(referenceId)
	payload := map[string]any{
		"customer":     customerId,
		"amount_total": event.GetObjectValue("amount_total"),
		"currency":     strings.ToUpper(event.GetObjectValue("currency")),
		"event_type":   string(event.Type),
	}
	if err := model.CompleteSubscriptionOrderForScope(referenceId, common.GetJsonString(payload), model.PaymentProviderStripe, "", expectedTenantID, expectedMerchantID, legacyCallback); err == nil {
		logger.LogInfo(ctx, common.LogText("Stripe subscription order processed tenant_id=%d merchant_id=%d trade_no=%s event_type=%s client_ip=%s", expectedTenantID, expectedMerchantID, referenceId, string(event.Type), callerIp))
		return http.StatusOK
	} else if !errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			logger.LogWarn(ctx, common.LogText("Stripe subscription order rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", referenceId, expectedTenantID, expectedMerchantID, err.Error(), callerIp))
			return http.StatusForbidden
		}
		logger.LogError(ctx, common.LogText("Stripe subscription order processing failed trade_no=%s event_type=%s client_ip=%s error=%q", referenceId, string(event.Type), callerIp, err.Error()))
		return http.StatusOK
	}

	alreadyDone, err := model.RechargeStripeWithVerification(referenceId, customerId, callerIp, expectedTenantID, expectedMerchantID, legacyCallback)
	if err != nil {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			logger.LogWarn(ctx, common.LogText("Stripe top-up rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", referenceId, expectedTenantID, expectedMerchantID, err.Error(), callerIp))
			return http.StatusForbidden
		}
		logger.LogError(ctx, common.LogText("Stripe top-up processing failed trade_no=%s event_type=%s client_ip=%s error=%q", referenceId, string(event.Type), callerIp, err.Error()))
		return http.StatusOK
	}
	if alreadyDone {
		logger.LogInfo(ctx, common.LogText("Stripe duplicate webhook ignored trade_no=%s event_type=%s client_ip=%s", referenceId, string(event.Type), callerIp))
		return http.StatusOK
	}

	total, _ := strconv.ParseFloat(event.GetObjectValue("amount_total"), 64)
	currency := strings.ToUpper(event.GetObjectValue("currency"))
	logger.LogInfo(ctx, common.LogText("Stripe top-up succeeded tenant_id=%d trade_no=%s amount_total=%.2f currency=%s event_type=%s client_ip=%s", expectedTenantID, referenceId, total/100, currency, string(event.Type), callerIp))
	return http.StatusOK
}

func sessionExpiredForScope(ctx context.Context, event stripe.Event, expectedTenantID int, expectedMerchantID int, legacyCallback bool) int {
	referenceId := event.GetObjectValue("client_reference_id")
	status := event.GetObjectValue("status")
	if "expired" != status {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.expired has unexpected status, ignored trade_no=%s status=%s", referenceId, status))
		return http.StatusOK
	}

	if len(referenceId) == 0 {
		logger.LogWarn(ctx, common.LogText("Stripe checkout.expired missing order number"))
		return http.StatusOK
	}

	LockOrder(referenceId)
	defer UnlockOrder(referenceId)
	if err := model.ExpireSubscriptionOrderForScope(referenceId, model.PaymentProviderStripe, expectedTenantID, expectedMerchantID, legacyCallback); err == nil {
		logger.LogInfo(ctx, common.LogText("Stripe subscription order expired trade_no=%s", referenceId))
		return http.StatusOK
	} else if !errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			return http.StatusForbidden
		}
		logger.LogError(ctx, common.LogText("Stripe subscription order expiry processing failed trade_no=%s error=%q", referenceId, err.Error()))
		return http.StatusOK
	}

	err := model.UpdatePendingTopUpStatusForScope(referenceId, model.PaymentProviderStripe, common.TopUpStatusExpired, expectedTenantID, expectedMerchantID, legacyCallback)
	if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
		return http.StatusForbidden
	}
	if errors.Is(err, model.ErrTopUpNotFound) {
		logger.LogWarn(ctx, common.LogText("Stripe top-up order not found, cannot mark as expired trade_no=%s", referenceId))
		return http.StatusOK
	}
	if err != nil {
		logger.LogError(ctx, common.LogText("Stripe top-up order expiry processing failed trade_no=%s error=%q", referenceId, err.Error()))
		return http.StatusOK
	}

	logger.LogInfo(ctx, common.LogText("Stripe top-up order expired trade_no=%s", referenceId))
	return http.StatusOK
}

func genStripeLink(referenceId string, customerId string, email string, amount int64, successURL string, cancelURL string) (string, error) {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		return "", err
	}
	return genStripeLinkForConfig(settings, referenceId, customerId, email, amount, successURL, cancelURL)
}

func genStripeLinkForConfig(settings *model.TenantStripeSettings, referenceId string, customerId string, email string, amount int64, successURL string, cancelURL string) (string, error) {
	if settings == nil || (!strings.HasPrefix(settings.ApiSecret, "sk_") && !strings.HasPrefix(settings.ApiSecret, "rk_")) {
		return "", errors.New("invalid Stripe API key")
	}

	if successURL == "" {
		successURL = paymentReturnPath("/usage-logs")
	}
	if cancelURL == "" {
		cancelURL = paymentReturnPath("/wallet")
	}

	params := &stripe.CheckoutSessionParams{
		ClientReferenceID: stripe.String(referenceId),
		SuccessURL:        stripe.String(successURL),
		CancelURL:         stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Price:    stripe.String(settings.PriceId),
				Quantity: stripe.Int64(amount),
			},
		},
		Mode:                stripe.String(string(stripe.CheckoutSessionModePayment)),
		AllowPromotionCodes: stripe.Bool(settings.PromotionCodesEnabled),
	}

	if "" == customerId {
		if "" != email {
			params.CustomerEmail = stripe.String(email)
		}

		params.CustomerCreation = stripe.String(string(stripe.CheckoutSessionCustomerCreationAlways))
	} else {
		params.Customer = stripe.String(customerId)
	}

	return stripeSessionCreator(settings.ApiSecret, params)
}

func GetChargedAmount(count float64, user model.User) float64 {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		topUpGroupRatio := common.GetTopupGroupRatio(user.Group)
		if topUpGroupRatio == 0 {
			topUpGroupRatio = 1
		}
		return count * topUpGroupRatio
	}
	return getChargedAmountForSettings(count, user.Group, settings)
}

func getChargedAmountForSettings(count float64, group string, settings *model.TenantStripeSettings) float64 {
	topUpGroupRatio := settings.TopupGroupRatioFor(group)
	if topUpGroupRatio == 0 {
		topUpGroupRatio = 1
	}

	return count * topUpGroupRatio
}

func getStripeCreditedQuota(amount int64, group string) decimal.Decimal {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		topUpGroupRatio := common.GetTopupGroupRatio(group)
		if topUpGroupRatio == 0 {
			topUpGroupRatio = 1
		}
		return decimal.NewFromInt(amount).
			Mul(decimal.NewFromFloat(topUpGroupRatio)).
			Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	}
	return getStripeCreditedQuotaForSettings(amount, group, settings)
}

func getStripeCreditedQuotaForSettings(amount int64, group string, settings *model.TenantStripeSettings) decimal.Decimal {
	topUpGroupRatio := settings.TopupGroupRatioFor(group)
	if topUpGroupRatio == 0 {
		topUpGroupRatio = 1
	}
	return decimal.NewFromInt(amount).
		Mul(decimal.NewFromFloat(topUpGroupRatio)).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
}

func getStripePayMoney(amount float64, group string) float64 {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		return amount * setting.StripeUnitPrice
	}
	return getStripePayMoneyForSettings(amount, group, settings)
}

func getStripePayMoneyForSettings(amount float64, group string, settings *model.TenantStripeSettings) float64 {
	originalAmount := amount
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		amount = amount / common.QuotaPerUnit
	}
	topupGroupRatio := settings.TopupGroupRatioFor(group)
	if topupGroupRatio == 0 {
		topupGroupRatio = 1
	}
	discount := 1.0
	if settings != nil {
		if ds, ok := settings.AmountDiscount[int(originalAmount)]; ok {
			if ds > 0 {
				discount = ds
			}
		}
	}
	unitPrice := setting.StripeUnitPrice
	if settings != nil {
		unitPrice = settings.UnitPrice
	}
	return amount * unitPrice * topupGroupRatio * discount
}

func getStripeMinTopup() int64 {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		return int64(setting.StripeMinTopUp)
	}
	return getStripeMinTopupForSettings(settings)
}

func getStripeMinTopupForSettings(settings *model.TenantStripeSettings) int64 {
	minTopup := setting.StripeMinTopUp
	if settings != nil {
		minTopup = settings.MinTopUp
	}
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		minTopup = minTopup * int(common.QuotaPerUnit)
	}
	return int64(minTopup)
}
