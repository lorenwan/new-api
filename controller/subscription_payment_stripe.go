package controller

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stripe/stripe-go/v81"
	"github.com/stripe/stripe-go/v81/checkout/session"
	"github.com/thanhpk/randstr"
)

type SubscriptionStripePayRequest struct {
	PlanId int `json:"plan_id"`
}

var stripeSubscriptionLinkCreator = genStripeSubscriptionLinkForConfig

func SubscriptionRequestStripePay(c *gin.Context) {
	if !requirePaymentCompliance(c) {
		return
	}

	var req SubscriptionStripePayRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.PlanId <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	tenantID, isDefault := resolveCatalogTenant(c)
	plan, err := model.GetSubscriptionPlanById(req.PlanId, tenantID)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !plan.Enabled {
		common.ApiErrorT(c, "Subscription plan is not enabled")
		return
	}
	if plan.StripePriceId == "" {
		common.ApiErrorT(c, "StripePriceId is not configured for this plan")
		return
	}
	stripeSettings, err := model.GetTenantStripeSettings(tenantID, isDefault)
	if err != nil || (!strings.HasPrefix(stripeSettings.ApiSecret, "sk_") && !strings.HasPrefix(stripeSettings.ApiSecret, "rk_")) {
		common.ApiErrorT(c, "Stripe is not configured or key is invalid")
		return
	}
	if strings.TrimSpace(stripeSettings.WebhookSecret) == "" {
		common.ApiErrorT(c, "Stripe webhook is not configured")
		return
	}

	userId := c.GetInt("id")
	user, err := model.GetUserById(userId, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if user == nil {
		common.ApiErrorT(c, "User does not exist")
		return
	}

	if plan.MaxPurchasePerUser > 0 {
		count, err := model.CountUserSubscriptionsByPlan(userId, plan.Id, tenantID)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		if count >= int64(plan.MaxPurchasePerUser) {
			common.ApiErrorT(c, "Purchase limit for this plan has been reached")
			return
		}
	}

	var merchantID int
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalStripeMerchantConfig(stripeSettings.StripeMerchantConfig)
		if marshalErr != nil {
			common.ApiErrorT(c, "Stripe is not configured or key is invalid")
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderStripe, model.MerchantEnvLive, cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
	}

	reference := fmt.Sprintf("sub-stripe-ref-%d-%d-%s", user.Id, time.Now().UnixMilli(), randstr.String(4))
	referenceId := "sub_ref_" + common.Sha1([]byte(reference))

	stripeCustomer := ""
	if isDefault {
		stripeCustomer = user.StripeCustomer
	}
	successURL := tenantPaymentReturnPath(c, "/wallet")
	cancelURL := tenantPaymentReturnPath(c, "/wallet")

	payLink, err := stripeSubscriptionLinkCreator(stripeSettings, referenceId, stripeCustomer, user.Email, plan.StripePriceId, successURL, cancelURL)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Stripe failed to create subscription payment link tenant_id=%d trade_no=%s plan_id=%d error=%q", tenantID, referenceId, plan.Id, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	order := &model.SubscriptionOrder{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            userId,
		PlanId:            plan.Id,
		Money:             plan.PriceAmount,
		TradeNo:           referenceId,
		PaymentMethod:     model.PaymentMethodStripe,
		PaymentProvider:   model.PaymentProviderStripe,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	if err := order.Insert(); err != nil {
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"pay_link": payLink,
		},
	})
}

func genStripeSubscriptionLink(referenceId string, customerId string, email string, priceId string) (string, error) {
	settings, err := model.GetTenantStripeSettings(0, true)
	if err != nil {
		return "", err
	}
	return genStripeSubscriptionLinkForConfig(settings, referenceId, customerId, email, priceId, paymentReturnPath("/wallet"), paymentReturnPath("/wallet"))
}

func genStripeSubscriptionLinkForConfig(settings *model.TenantStripeSettings, referenceId string, customerId string, email string, priceId string, successURL string, cancelURL string) (string, error) {
	if settings == nil || strings.TrimSpace(settings.ApiSecret) == "" {
		return "", fmt.Errorf("stripe is not configured")
	}
	if successURL == "" {
		successURL = paymentReturnPath("/wallet")
	}
	if cancelURL == "" {
		cancelURL = paymentReturnPath("/wallet")
	}
	stripe.Key = settings.ApiSecret

	params := &stripe.CheckoutSessionParams{
		ClientReferenceID: stripe.String(referenceId),
		SuccessURL:        stripe.String(successURL),
		CancelURL:         stripe.String(cancelURL),
		LineItems: []*stripe.CheckoutSessionLineItemParams{
			{
				Price:    stripe.String(priceId),
				Quantity: stripe.Int64(1),
			},
		},
		Mode: stripe.String(string(stripe.CheckoutSessionModeSubscription)),
	}

	if "" == customerId {
		if "" != email {
			params.CustomerEmail = stripe.String(email)
		}
		params.CustomerCreation = stripe.String(string(stripe.CheckoutSessionCustomerCreationAlways))
	} else {
		params.Customer = stripe.String(customerId)
	}

	result, err := session.New(params)
	if err != nil {
		return "", err
	}
	return result.URL, nil
}
