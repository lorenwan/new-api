package controller

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

type SubscriptionEpayPayRequest struct {
	PlanId        int    `json:"plan_id"`
	PaymentMethod string `json:"payment_method"`
}

func SubscriptionRequestEpay(c *gin.Context) {
	if !requirePaymentCompliance(c) {
		return
	}

	var req SubscriptionEpayPayRequest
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
	if plan.PriceAmount < 0.01 {
		common.ApiErrorT(c, "Plan amount is too low")
		return
	}
	epaySettings, err := model.GetTenantEpaySettings(tenantID, isDefault)
	if err != nil {
		common.ApiErrorT(c, "Payment information has not been configured by administrator")
		return
	}
	if !epaySettings.ContainsPayMethod(req.PaymentMethod) {
		common.ApiErrorT(c, "Payment method does not exist")
		return
	}

	userId := c.GetInt("id")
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

	client := buildEpayClientFromConfig(epaySettings.EpayMerchantConfig)
	if client == nil {
		common.ApiErrorT(c, "Payment information has not been configured by administrator")
		return
	}

	var merchantID int
	var callbackRef string
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalEpayMerchantConfig(epaySettings.EpayMerchantConfig)
		if marshalErr != nil {
			common.ApiErrorT(c, "Payment information has not been configured by administrator")
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderEpay, model.MerchantEnvLive, cfgJSON)
		if merchantErr != nil {
			common.ApiErrorT(c, "Failed to create order")
			return
		}
		merchantID = merchant.ID
		callbackRef = merchant.CallbackRef
	}

	callBackAddress := strings.TrimRight(getCallbackAddressForSettings(epaySettings), "/")
	returnUrl, err := url.Parse(callBackAddress + "/api/subscription/epay/return")
	if err != nil {
		common.ApiErrorT(c, "Callback URL configuration error")
		return
	}
	notifyPath := "/api/subscription/epay/notify"
	if !isDefault && callbackRef != "" {
		notifyPath = fmt.Sprintf("/api/payment/callback/%s/epay_notify", url.PathEscape(callbackRef))
	}
	notifyUrl, err := url.Parse(callBackAddress + notifyPath)
	if err != nil {
		common.ApiErrorT(c, "Callback URL configuration error")
		return
	}

	tradeNo := fmt.Sprintf("%s%d", common.GetRandomString(6), time.Now().Unix())
	tradeNo = fmt.Sprintf("SUBUSR%dNO%s", userId, tradeNo)

	order := &model.SubscriptionOrder{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            userId,
		PlanId:            plan.Id,
		Money:             plan.PriceAmount,
		TradeNo:           tradeNo,
		PaymentMethod:     req.PaymentMethod,
		PaymentProvider:   model.PaymentProviderEpay,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	if err := order.Insert(); err != nil {
		common.ApiErrorT(c, "Failed to create order")
		return
	}
	uri, params, err := client.Purchase(&epay.PurchaseArgs{
		Type:           req.PaymentMethod,
		ServiceTradeNo: tradeNo,
		Name:           fmt.Sprintf("SUB:%s", plan.Title),
		Money:          strconv.FormatFloat(plan.PriceAmount, 'f', 2, 64),
		Device:         epay.PC,
		NotifyUrl:      notifyUrl,
		ReturnUrl:      returnUrl,
	})
	if err != nil {
		_ = model.ExpireSubscriptionOrderForScope(tradeNo, model.PaymentProviderEpay, tenantID, merchantID, tenantID == 0)
		common.ApiErrorT(c, "Failed to start payment")
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "success", "data": params, "url": uri})
}

func SubscriptionEpayNotify(c *gin.Context) {
	params, err := parseEpayCallbackParams(c)
	if err != nil || len(params) == 0 {
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	var verifiedMerchantID int
	client := GetEpayClient()
	verifyInfo, ok, _ := verifyEpayParams(client, params)
	if !ok {
		if fallbackClient, fallbackMerchantID := resolveLegacyOrderFallbackClient(params["out_trade_no"]); fallbackClient != nil {
			verifyInfo, ok, _ = verifyEpayParams(fallbackClient, params)
			if ok {
				verifiedMerchantID = fallbackMerchantID
			}
		}
	}
	if !ok {
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	if verifyInfo.TradeStatus != epay.StatusTradeSuccess {
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	LockOrder(verifyInfo.ServiceTradeNo)
	defer UnlockOrder(verifyInfo.ServiceTradeNo)

	if err := model.CompleteSubscriptionOrderForScope(verifyInfo.ServiceTradeNo, common.GetJsonString(verifyInfo), model.PaymentProviderEpay, verifyInfo.Type, 0, verifiedMerchantID, true, params["money"]); err != nil {
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	_, _ = c.Writer.Write([]byte("success"))
}

// SubscriptionEpayReturn handles browser return after payment.
// It verifies the payload and completes the order, then redirects to console.
func SubscriptionEpayReturn(c *gin.Context) {
	params, err := parseEpayCallbackParams(c)
	if err != nil || len(params) == 0 {
		c.Redirect(http.StatusFound, paymentReturnPath("/wallet?pay=fail"))
		return
	}

	order := model.GetSubscriptionOrderByTradeNo(params["out_trade_no"])
	redirectTenantID := 0
	if order != nil {
		redirectTenantID = order.TenantID
	}

	var client *epay.Client
	expectedTenantID := 0
	expectedMerchantID := 0
	legacyCallback := true
	if order != nil && order.PaymentMerchantID > 0 {
		merchant, merchantErr := model.GetTenantPaymentMerchantByID(order.PaymentMerchantID)
		if merchantErr != nil || merchant.Provider != model.PaymentProviderEpay || (merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated) {
			c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=fail"))
			return
		}
		cfg, cfgErr := model.ParseEpayMerchantConfig(merchant.Config)
		if cfgErr != nil {
			c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=fail"))
			return
		}
		client = buildEpayClientFromConfig(cfg)
		expectedTenantID = merchant.TenantID
		expectedMerchantID = merchant.ID
		legacyCallback = false
	} else {
		client = GetEpayClient()
	}

	verifyInfo, ok, _ := verifyEpayParams(client, params)
	if !ok {
		c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=fail"))
		return
	}
	if verifyInfo.TradeStatus == epay.StatusTradeSuccess {
		LockOrder(verifyInfo.ServiceTradeNo)
		defer UnlockOrder(verifyInfo.ServiceTradeNo)
		if err := model.CompleteSubscriptionOrderForScope(verifyInfo.ServiceTradeNo, common.GetJsonString(verifyInfo), model.PaymentProviderEpay, verifyInfo.Type, expectedTenantID, expectedMerchantID, legacyCallback, params["money"]); err != nil {
			c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=fail"))
			return
		}
		c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=success"))
		return
	}
	c.Redirect(http.StatusFound, tenantPaymentReturnPathByTenantID(redirectTenantID, "/wallet?pay=pending"))
}
