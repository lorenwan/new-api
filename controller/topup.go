package controller

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/shopspring/decimal"
)

func GetTopUpInfo(c *gin.Context) {
	complianceConfirmed := operation_setting.IsPaymentComplianceConfirmed()
	tenantID, isDefault := resolveCatalogTenant(c)
	epaySettings, err := model.GetTenantEpaySettings(tenantID, isDefault)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !isDefault {
		stripeSettings, sErr := model.GetTenantStripeSettings(tenantID, false)
		if sErr != nil {
			common.ApiError(c, sErr)
			return
		}
		creemSettings, cErr := model.GetTenantCreemSettings(tenantID, false)
		if cErr != nil {
			common.ApiError(c, cErr)
			return
		}
		waffoSettings, wErr := model.GetTenantWaffoSettings(tenantID, false)
		if wErr != nil {
			common.ApiError(c, wErr)
			return
		}
		pancakeSettings, pErr := model.GetTenantWaffoPancakeSettings(tenantID, false)
		if pErr != nil {
			common.ApiError(c, pErr)
			return
		}
		epayEnabled := epaySettings.IsEpayTopUpEnabled(complianceConfirmed)
		stripeEnabled := stripeSettings.IsTopUpEnabled(complianceConfirmed)
		creemEnabled := creemSettings.IsTopUpEnabled(complianceConfirmed)
		waffoPancakeEnabled := pancakeSettings.IsTopUpEnabled(complianceConfirmed)
		waffoEnabled := waffoSettings.IsTopUpEnabled(complianceConfirmed)
		payMethods := []map[string]string{}
		if epayEnabled {
			for _, m := range epaySettings.PayMethods {
				payMethods = append(payMethods, maps.Clone(m))
			}
		}
		if stripeEnabled {
			hasStripe := false
			for _, m := range payMethods {
				if m["type"] == model.PaymentMethodStripe {
					hasStripe = true
					break
				}
			}
			if !hasStripe {
				payMethods = append(payMethods, map[string]string{
					"name":      "Stripe",
					"type":      model.PaymentMethodStripe,
					"color":     "#635BFF",
					"min_topup": strconv.Itoa(stripeSettings.MinTopUp),
				})
			}
		}
		if waffoPancakeEnabled {
			hasPancake := false
			for _, m := range payMethods {
				if m["type"] == model.PaymentMethodWaffoPancake {
					hasPancake = true
					break
				}
			}
			if !hasPancake {
				payMethods = append(payMethods, map[string]string{
					"name":      "Waffo Pancake",
					"type":      model.PaymentMethodWaffoPancake,
					"color":     "#F97316",
					"min_topup": strconv.Itoa(pancakeSettings.MinTopUp),
				})
			}
		}
		if waffoEnabled {
			hasWaffo := false
			for _, m := range payMethods {
				if m["type"] == model.PaymentMethodWaffo {
					hasWaffo = true
					break
				}
			}
			if !hasWaffo {
				payMethods = append(payMethods, map[string]string{
					"name":      "Waffo (Global Payment)",
					"type":      model.PaymentMethodWaffo,
					"color":     "#3B82F6",
					"min_topup": strconv.Itoa(waffoSettings.MinTopUp),
				})
			}
		}
		var creemProducts any = []any{}
		if err := common.UnmarshalJsonStr(creemSettings.Products, &creemProducts); err != nil {
			creemProducts = creemSettings.Products
		}
		common.ApiSuccess(c, gin.H{
			"enable_online_topup":              epayEnabled,
			"enable_stripe_topup":              stripeEnabled,
			"enable_creem_topup":               creemEnabled,
			"enable_waffo_topup":               waffoEnabled,
			"enable_waffo_pancake_topup":       waffoPancakeEnabled,
			"enable_redemption":                complianceConfirmed,
			"payment_compliance_confirmed":     complianceConfirmed,
			"payment_compliance_terms_version": operation_setting.CurrentComplianceTermsVersion,
			"waffo_pay_methods": func() any {
				if waffoEnabled {
					return waffoSettings.PayMethods
				}
				return nil
			}(),
			"creem_products":          creemProducts,
			"pay_methods":             payMethods,
			"min_topup":               epaySettings.MinTopUp,
			"stripe_min_topup":        stripeSettings.MinTopUp,
			"waffo_min_topup":         waffoSettings.MinTopUp,
			"waffo_pancake_min_topup": pancakeSettings.MinTopUp,
			"amount_options":          epaySettings.AmountOptions,
			"discount":                epaySettings.AmountDiscount,
			"topup_link":              epaySettings.TopUpLink,
		})
		return
	}

	// 获取支付方式
	payMethods := operation_setting.PayMethods
	if !complianceConfirmed {
		payMethods = []map[string]string{}
	}

	// 如果启用了 Stripe 支付，添加到支付方法列表
	if isStripeTopUpEnabled() {
		// 检查是否已经包含 Stripe
		hasStripe := false
		for _, method := range payMethods {
			if method["type"] == "stripe" {
				hasStripe = true
				break
			}
		}

		if !hasStripe {
			stripeMethod := map[string]string{
				"name":      "Stripe",
				"type":      "stripe",
				"color":     "#635BFF",
				"min_topup": strconv.Itoa(setting.StripeMinTopUp),
			}
			payMethods = append(payMethods, stripeMethod)
		}
	}

	// Waffo Pancake is displayed above the standard Waffo gateway.
	enableWaffoPancake := isWaffoPancakeTopUpEnabled()
	if enableWaffoPancake {
		hasWaffoPancake := false
		for _, method := range payMethods {
			if method["type"] == model.PaymentMethodWaffoPancake {
				hasWaffoPancake = true
				break
			}
		}

		if !hasWaffoPancake {
			payMethods = append(payMethods, map[string]string{
				"name":      "Waffo Pancake",
				"type":      model.PaymentMethodWaffoPancake,
				"color":     "#F97316",
				"min_topup": strconv.Itoa(setting.WaffoPancakeMinTopUp),
			})
		}
	}

	// 如果启用了 Waffo 支付，添加到支付方法列表
	enableWaffo := isWaffoTopUpEnabled()
	if enableWaffo {
		hasWaffo := false
		for _, method := range payMethods {
			if method["type"] == model.PaymentMethodWaffo {
				hasWaffo = true
				break
			}
		}

		if !hasWaffo {
			waffoMethod := map[string]string{
				"name":      "Waffo (Global Payment)",
				"type":      model.PaymentMethodWaffo,
				"color":     "#3B82F6",
				"min_topup": strconv.Itoa(setting.WaffoMinTopUp),
			}
			payMethods = append(payMethods, waffoMethod)
		}
	}

	data := gin.H{
		"enable_online_topup":              isEpayTopUpEnabled(),
		"enable_stripe_topup":              isStripeTopUpEnabled(),
		"enable_creem_topup":               isCreemTopUpEnabled(),
		"enable_waffo_topup":               enableWaffo,
		"enable_waffo_pancake_topup":       enableWaffoPancake,
		"enable_redemption":                complianceConfirmed,
		"payment_compliance_confirmed":     complianceConfirmed,
		"payment_compliance_terms_version": operation_setting.CurrentComplianceTermsVersion,
		"waffo_pay_methods": func() any {
			if enableWaffo {
				return setting.GetWaffoPayMethods()
			}
			return nil
		}(),
		"creem_products":          setting.CreemProducts,
		"pay_methods":             payMethods,
		"min_topup":               operation_setting.MinTopUp,
		"stripe_min_topup":        setting.StripeMinTopUp,
		"waffo_min_topup":         setting.WaffoMinTopUp,
		"waffo_pancake_min_topup": setting.WaffoPancakeMinTopUp,
		"amount_options":          operation_setting.GetPaymentSetting().AmountOptions,
		"discount":                operation_setting.GetPaymentSetting().AmountDiscount,
		"topup_link":              common.TopUpLink,
	}
	common.ApiSuccess(c, data)
}

type EpayRequest struct {
	Amount        int64  `json:"amount"`
	PaymentMethod string `json:"payment_method"`
}

type AmountRequest struct {
	Amount int64 `json:"amount"`
}

func buildEpayClientFromConfig(cfg model.EpayMerchantConfig) *epay.Client {
	if strings.TrimSpace(cfg.PayAddress) == "" || strings.TrimSpace(cfg.EpayId) == "" {
		return nil
	}
	epayCfg := &epay.Config{
		PartnerID: cfg.EpayId,
		Key:       cfg.EpayKey,
	}
	if strings.EqualFold(cfg.SignType, operation_setting.EpaySignTypeRSA) {
		epayCfg.SignType = epay.SignTypeRSA
		epayCfg.MerchantPrivateKey = cfg.MerchantPrivateKey
		epayCfg.PlatformPublicKey = cfg.PlatformPublicKey
	} else if strings.TrimSpace(cfg.EpayKey) == "" {
		return nil
	}
	withUrl, err := epay.NewClient(epayCfg, cfg.PayAddress)
	if err != nil {
		return nil
	}
	return withUrl
}

func GetEpayClient() *epay.Client {
	settings, err := model.GetTenantEpaySettings(0, true)
	if err != nil {
		return nil
	}
	return buildEpayClientFromConfig(settings.EpayMerchantConfig)
}

func epayCallbackPartnerMatches(client *epay.Client, params map[string]string) bool {
	if client == nil || client.Config == nil {
		return false
	}
	expectedPID := strings.TrimSpace(client.Config.PartnerID)
	if expectedPID == "" {
		return false
	}
	callbackPID := strings.TrimSpace(params["pid"])
	if !strings.EqualFold(client.Config.SignType, epay.SignTypeRSA) {
		return callbackPID == "" || callbackPID == expectedPID
	}
	return callbackPID == expectedPID
}

func getCallbackAddressForSettings(cfg *model.TenantEpaySettings) string {
	if cfg != nil && strings.TrimSpace(cfg.CustomCallbackAddress) != "" {
		return cfg.CustomCallbackAddress
	}
	return system_setting.ServerAddress
}

func resolveUserGroupForTopUp(c *gin.Context, userId int, tenantID int, isDefault bool) (string, error) {
	if c != nil {
		if raw, ok := c.Get("tenant_scope"); ok {
			if scope, ok := raw.(middleware.TenantScope); ok && strings.TrimSpace(scope.Group) != "" {
				return scope.Group, nil
			}
		}
	}
	if !isDefault && tenantID > 0 {
		var membership model.TenantMembership
		if err := model.DB.Select("group").Where("tenant_id = ? AND user_id = ? AND status = ?", tenantID, userId, common.UserStatusEnabled).First(&membership).Error; err != nil {
			return "", err
		}
		if strings.TrimSpace(membership.Group) != "" {
			return membership.Group, nil
		}
		return "default", nil
	}
	return model.GetUserGroup(userId, true)
}

func getPayMoney(amount int64, group string) float64 {
	settings, err := model.GetTenantEpaySettings(0, true)
	if err != nil {
		settings = &model.TenantEpaySettings{
			Price:           operation_setting.Price,
			TopupGroupRatio: common.DefaultTopupGroupRatioCopy(),
			AmountDiscount:  operation_setting.GetPaymentSetting().AmountDiscount,
		}
	}
	return getPayMoneyForSettings(amount, group, settings)
}

func getPayMoneyForSettings(amount int64, group string, settings *model.TenantEpaySettings) float64 {
	dAmount := decimal.NewFromInt(amount)
	// 充值金额以“展示类型”为准：
	// - USD/CNY: 前端传 amount 为金额单位；TOKENS: 前端传 tokens，需要换成 USD 金额
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		dAmount = dAmount.Div(dQuotaPerUnit)
	}

	topupGroupRatio := settings.TopupGroupRatioFor(group)
	if topupGroupRatio == 0 {
		topupGroupRatio = 1
	}

	dTopupGroupRatio := decimal.NewFromFloat(topupGroupRatio)
	dPrice := decimal.NewFromFloat(settings.Price)
	// apply optional preset discount by the original request amount (if configured), default 1.0
	discount := 1.0
	if settings != nil {
		if ds, ok := settings.AmountDiscount[int(amount)]; ok {
			if ds > 0 {
				discount = ds
			}
		}
	}
	dDiscount := decimal.NewFromFloat(discount)

	payMoney := dAmount.Mul(dPrice).Mul(dTopupGroupRatio).Mul(dDiscount)

	return payMoney.InexactFloat64()
}

func getMinTopup() int64 {
	settings, err := model.GetTenantEpaySettings(0, true)
	if err != nil {
		return getMinTopupForSettings(&model.TenantEpaySettings{MinTopUp: operation_setting.MinTopUp})
	}
	return getMinTopupForSettings(settings)
}

func getMinTopupForSettings(settings *model.TenantEpaySettings) int64 {
	minTopup := operation_setting.MinTopUp
	if settings != nil {
		minTopup = settings.MinTopUp
	}
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		dMinTopup := decimal.NewFromInt(int64(minTopup))
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		quota, err := common.WalletQuotaFromDecimalStrict(dMinTopup.Mul(dQuotaPerUnit))
		if err != nil {
			return common.MaxWalletQuota
		}
		minTopup = quota
	}
	return int64(minTopup)
}

func getTopUpQuota(amount int64) (int, error) {
	quota := decimal.NewFromInt(amount)
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		quotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		quota = decimal.NewFromInt(quota.Div(quotaPerUnit).IntPart()).Mul(quotaPerUnit)
	} else {
		quota = quota.Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	}
	return common.WalletQuotaFromDecimalStrict(quota)
}

func getMaxTopUpAmount() int64 {
	if common.QuotaPerUnit <= 0 {
		return 0
	}
	quotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
	maxStoredAmount := decimal.NewFromInt(common.MaxWalletQuota).
		Div(quotaPerUnit).
		Floor()
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		return maxStoredAmount.Add(decimal.NewFromInt(1)).
			Mul(quotaPerUnit).
			Ceil().
			Sub(decimal.NewFromInt(1)).
			IntPart()
	}
	return maxStoredAmount.IntPart()
}

func validateCreditedQuota(quota decimal.Decimal) (int, error) {
	value, err := common.WalletQuotaFromDecimalStrict(quota)
	if err != nil {
		return 0, common.NewMessage("Top-up quota exceeds the range the system can represent")
	}
	if value <= 0 {
		return 0, common.NewMessage("Top-up quota must be greater than 0")
	}
	return value, nil
}

func validateTopUpQuota(amount int64) (int, error) {
	quota, err := getTopUpQuota(amount)
	if err == nil && quota > 0 {
		return quota, nil
	}
	maxAmount := getMaxTopUpAmount()
	if maxAmount > 0 && amount > maxAmount {
		return 0, common.NewMessage("Top-up amount cannot exceed {{max}}", map[string]any{"max": maxAmount})
	}
	return 0, common.NewMessage("Invalid top-up amount")
}

// paymentError answers payment endpoints in their {"message": "error",
// "data": text} shape. When err is or wraps a *common.Message, the response
// also carries message_key and message_params for the web console.
func paymentError(c *gin.Context, err error) {
	body := gin.H{"message": "error", "data": err.Error()}
	var message *common.Message
	if errors.As(err, &message) {
		maps.Copy(body, message.Fields())
	}
	c.JSON(http.StatusOK, body)
}

func rejectInvalidCreditedQuota(c *gin.Context, userId int, quota decimal.Decimal) bool {
	return rejectInvalidCreditedQuotaForTenant(c, 0, true, userId, quota)
}

func rejectInvalidCreditedQuotaForTenant(c *gin.Context, tenantID int, isDefault bool, userId int, quota decimal.Decimal) bool {
	creditedQuota, err := validateCreditedQuota(quota)
	if err == nil {
		err = model.ValidateTopUpQuotaCapacityForTenant(tenantID, isDefault, userId, creditedQuota)
	}
	if err != nil {
		paymentError(c, err)
		return true
	}
	return false
}

func rejectInvalidTopUpQuota(c *gin.Context, userId int, amount int64) bool {
	return rejectInvalidTopUpQuotaForTenant(c, 0, true, userId, amount)
}

func rejectInvalidTopUpQuotaForTenant(c *gin.Context, tenantID int, isDefault bool, userId int, amount int64) bool {
	creditedQuota, err := validateTopUpQuota(amount)
	if err == nil {
		err = model.ValidateTopUpQuotaCapacityForTenant(tenantID, isDefault, userId, creditedQuota)
	}
	if err != nil {
		paymentError(c, err)
		return true
	}
	return false
}

func RequestEpay(c *gin.Context) {
	var req EpayRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	tenantID, isDefault := resolveCatalogTenant(c)
	epaySettings, err := model.GetTenantEpaySettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
		return
	}
	minTopup := getMinTopupForSettings(epaySettings)
	if req.Amount < minTopup {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": minTopup}))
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
	payMoney := getPayMoneyForSettings(req.Amount, group, epaySettings)
	if payMoney < 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}

	if !epaySettings.ContainsPayMethod(req.PaymentMethod) {
		paymentError(c, common.NewMessage("Payment method does not exist"))
		return
	}

	client := buildEpayClientFromConfig(epaySettings.EpayMerchantConfig)
	if client == nil {
		paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
		return
	}

	var merchantID int
	var callbackRef string
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalEpayMerchantConfig(epaySettings.EpayMerchantConfig)
		if marshalErr != nil {
			paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderEpay, model.MerchantEnvLive, cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
		callbackRef = merchant.CallbackRef
	}

	callBackAddress := strings.TrimRight(getCallbackAddressForSettings(epaySettings), "/")
	returnUrl, _ := url.Parse(tenantPaymentReturnPath(c, "/usage-logs"))
	notifyPath := "/api/user/epay/notify"
	if !isDefault && callbackRef != "" {
		notifyPath = fmt.Sprintf("/api/payment/callback/%s/epay_notify", url.PathEscape(callbackRef))
	}
	notifyUrl, _ := url.Parse(callBackAddress + notifyPath)
	tradeNo := fmt.Sprintf("%s%d", common.GetRandomString(6), time.Now().Unix())
	tradeNo = fmt.Sprintf("USR%dNO%s", id, tradeNo)
	uri, params, err := client.Purchase(&epay.PurchaseArgs{
		Type:           req.PaymentMethod,
		ServiceTradeNo: tradeNo,
		Name:           fmt.Sprintf("TUC%d", req.Amount),
		Money:          strconv.FormatFloat(payMoney, 'f', 2, 64),
		Device:         epay.PC,
		NotifyUrl:      notifyUrl,
		ReturnUrl:      returnUrl,
	})
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Epay failed to start payment user_id=%d trade_no=%s payment_method=%s amount=%d error=%q", id, tradeNo, req.PaymentMethod, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}
	amount := req.Amount
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		dAmount := decimal.NewFromInt(int64(amount))
		dQuotaPerUnit := decimal.NewFromFloat(common.QuotaPerUnit)
		amount = dAmount.Div(dQuotaPerUnit).IntPart()
	}
	topUp := &model.TopUp{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            id,
		Amount:            amount,
		Money:             payMoney,
		TradeNo:           tradeNo,
		PaymentMethod:     req.PaymentMethod,
		PaymentProvider:   model.PaymentProviderEpay,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	err = topUp.Insert()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Epay failed to create top-up order user_id=%d trade_no=%s payment_method=%s amount=%d error=%q", id, tradeNo, req.PaymentMethod, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}
	logger.LogInfo(c.Request.Context(), common.LogText("Epay top-up order created tenant_id=%d merchant_id=%d user_id=%d trade_no=%s payment_method=%s amount=%d money=%.2f", tenantID, merchantID, id, tradeNo, req.PaymentMethod, req.Amount, payMoney))
	c.JSON(http.StatusOK, gin.H{"message": "success", "data": params, "url": uri})
}

// tradeNo lock
var orderLocks sync.Map
var createLock sync.Mutex

// refCountedMutex 带引用计数的互斥锁，确保最后一个使用者才从 map 中删除
type refCountedMutex struct {
	mu       sync.Mutex
	refCount int
}

// LockOrder 尝试对给定订单号加锁
func LockOrder(tradeNo string) {
	createLock.Lock()
	var rcm *refCountedMutex
	if v, ok := orderLocks.Load(tradeNo); ok {
		rcm = v.(*refCountedMutex)
	} else {
		rcm = &refCountedMutex{}
		orderLocks.Store(tradeNo, rcm)
	}
	rcm.refCount++
	createLock.Unlock()
	rcm.mu.Lock()
}

// UnlockOrder 释放给定订单号的锁
func UnlockOrder(tradeNo string) {
	v, ok := orderLocks.Load(tradeNo)
	if !ok {
		return
	}
	rcm := v.(*refCountedMutex)
	rcm.mu.Unlock()

	createLock.Lock()
	rcm.refCount--
	if rcm.refCount == 0 {
		orderLocks.Delete(tradeNo)
	}
	createLock.Unlock()
}

func parseEpayCallbackParams(c *gin.Context) (map[string]string, error) {
	if c.Request.Method == http.MethodPost {
		if err := c.Request.ParseForm(); err != nil {
			return nil, err
		}
		return lo.Reduce(lo.Keys(c.Request.PostForm), func(r map[string]string, t string, _ int) map[string]string {
			r[t] = c.Request.PostForm.Get(t)
			return r
		}, map[string]string{}), nil
	}
	return lo.Reduce(lo.Keys(c.Request.URL.Query()), func(r map[string]string, t string, _ int) map[string]string {
		r[t] = c.Request.URL.Query().Get(t)
		return r
	}, map[string]string{}), nil
}

func verifyEpayParams(client *epay.Client, params map[string]string) (*epay.VerifyRes, bool, error) {
	if client == nil {
		return nil, false, errors.New("epay client not initialized")
	}
	verifyInfo, err := client.Verify(params)
	if err != nil || !verifyInfo.VerifyStatus {
		return nil, false, err
	}
	if !epayCallbackPartnerMatches(client, params) {
		return nil, false, nil
	}
	return verifyInfo, true, nil
}

func settleEpayCallback(c *gin.Context, verifyInfo *epay.VerifyRes, expectedTenantID, expectedMerchantID int, callbackMoney string, legacyCallback bool) {
	logger.LogInfo(c.Request.Context(), common.LogText("Epay webhook signature verified tenant_id=%d merchant_id=%d trade_no=%s callback_type=%s trade_status=%s client_ip=%s", expectedTenantID, expectedMerchantID, verifyInfo.ServiceTradeNo, verifyInfo.Type, verifyInfo.TradeStatus, c.ClientIP()))

	if verifyInfo.TradeStatus == epay.StatusTradeSuccess {
		// 进程内锁只是优化；重复/并发回调的正确性由 RechargeEpayWithVerification 的
		// 数据库行锁 + 事务内状态校验保证（多实例部署下同样安全）。
		LockOrder(verifyInfo.ServiceTradeNo)
		defer UnlockOrder(verifyInfo.ServiceTradeNo)
		subErr := model.CompleteSubscriptionOrderForScope(verifyInfo.ServiceTradeNo, common.GetJsonString(verifyInfo), model.PaymentProviderEpay, verifyInfo.Type, expectedTenantID, expectedMerchantID, legacyCallback, callbackMoney)
		if subErr == nil {
			logger.LogInfo(c.Request.Context(), common.LogText("Epay subscription order processed tenant_id=%d merchant_id=%d trade_no=%s callback_type=%s client_ip=%s", expectedTenantID, expectedMerchantID, verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
			_, _ = c.Writer.Write([]byte("success"))
			return
		}
		if !errors.Is(subErr, model.ErrSubscriptionOrderNotFound) {
			switch {
			case errors.Is(subErr, model.ErrPaymentMethodMismatch),
				errors.Is(subErr, model.ErrPaymentMerchantMismatch),
				errors.Is(subErr, model.ErrPaymentTenantMismatch),
				errors.Is(subErr, model.ErrPaymentAmountMismatch):
				logger.LogWarn(c.Request.Context(), common.LogText("Epay subscription callback verification rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", verifyInfo.ServiceTradeNo, expectedTenantID, expectedMerchantID, subErr.Error(), c.ClientIP()))
			case errors.Is(subErr, model.ErrSubscriptionOrderStatusInvalid):
				logger.LogWarn(c.Request.Context(), common.LogText("Epay subscription order status invalid trade_no=%s callback_type=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
			default:
				logger.LogError(c.Request.Context(), common.LogText("Epay subscription order processing failed trade_no=%s client_ip=%s error=%q", verifyInfo.ServiceTradeNo, c.ClientIP(), subErr.Error()))
			}
			_, _ = c.Writer.Write([]byte("fail"))
			return
		}
		alreadyDone, err := model.RechargeEpayWithVerification(verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP(), expectedTenantID, expectedMerchantID, callbackMoney, legacyCallback)
		if err != nil {
			switch {
			case errors.Is(err, model.ErrTopUpNotFound):
				logger.LogWarn(c.Request.Context(), common.LogText("Epay callback order not found trade_no=%s callback_type=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
			case errors.Is(err, model.ErrPaymentMethodMismatch),
				errors.Is(err, model.ErrPaymentMerchantMismatch),
				errors.Is(err, model.ErrPaymentTenantMismatch),
				errors.Is(err, model.ErrPaymentAmountMismatch):
				logger.LogWarn(c.Request.Context(), common.LogText("Epay callback verification rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", verifyInfo.ServiceTradeNo, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
			case errors.Is(err, model.ErrTopUpStatusInvalid):
				logger.LogWarn(c.Request.Context(), common.LogText("Epay order status invalid trade_no=%s callback_type=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
			default:
				logger.LogError(c.Request.Context(), common.LogText("Epay top-up processing failed trade_no=%s client_ip=%s error=%q", verifyInfo.ServiceTradeNo, c.ClientIP(), err.Error()))
			}
			_, _ = c.Writer.Write([]byte("fail"))
			return
		}
		if alreadyDone {
			logger.LogInfo(c.Request.Context(), common.LogText("Epay duplicate callback ignored trade_no=%s callback_type=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
		} else {
			logger.LogInfo(c.Request.Context(), common.LogText("Epay top-up succeeded trade_no=%s callback_type=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, c.ClientIP()))
		}
	} else {
		logger.LogInfo(c.Request.Context(), common.LogText("Epay webhook ignored event trade_no=%s callback_type=%s trade_status=%s client_ip=%s", verifyInfo.ServiceTradeNo, verifyInfo.Type, verifyInfo.TradeStatus, c.ClientIP()))
	}
	_, _ = c.Writer.Write([]byte("success"))
}

func resolveLegacyOrderFallbackClient(tradeNo string) (*epay.Client, int) {
	if strings.TrimSpace(tradeNo) == "" || model.DB == nil {
		return nil, 0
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
		return nil, 0
	}
	if orderMerchantID <= 0 || orderProvider != model.PaymentProviderEpay {
		return nil, 0
	}
	defaultID, isDefault := model.ResolveTenantFilterTarget(model.DB, orderTenantID)
	if !isDefault && !(orderTenantID == 0 || (defaultID > 0 && orderTenantID == defaultID)) {
		return nil, 0
	}
	if orderTenantID > 0 && defaultID > 0 && orderTenantID != defaultID {
		return nil, 0
	}
	merchant, err := model.GetTenantPaymentMerchantByID(orderMerchantID)
	if err != nil || merchant.Provider != model.PaymentProviderEpay {
		return nil, 0
	}
	if merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated {
		return nil, 0
	}
	cfg, err := model.ParseEpayMerchantConfig(merchant.Config)
	if err != nil {
		return nil, 0
	}
	return buildEpayClientFromConfig(cfg), merchant.ID
}

// TenantPaymentCallback handles per-merchant tenant payment callbacks at
// /api/payment/callback/:merchant_ref/:operation.
func TenantPaymentCallback(c *gin.Context) {
	merchantRef := strings.TrimSpace(c.Param("merchant_ref"))
	operation := strings.TrimSpace(c.Param("operation"))
	switch operation {
	case "epay_notify", "stripe_webhook", "creem_webhook", "waffo_webhook", "waffo_pancake_webhook_test", "waffo_pancake_webhook_prod":
	default:
		c.String(http.StatusNotFound, "fail")
		return
	}
	merchant, err := model.GetTenantPaymentMerchantByCallbackRef(merchantRef)
	if err != nil || (merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated) {
		logger.LogWarn(c.Request.Context(), common.LogText("Tenant payment callback rejected unknown or inactive merchant_ref=%q operation=%q client_ip=%s", merchantRef, operation, c.ClientIP()))
		switch operation {
		case "epay_notify":
			_, _ = c.Writer.Write([]byte("fail"))
		case "waffo_pancake_webhook_test", "waffo_pancake_webhook_prod":
			c.String(http.StatusForbidden, "unknown merchant")
		default:
			c.AbortWithStatus(http.StatusForbidden)
		}
		return
	}
	switch operation {
	case "stripe_webhook":
		if merchant.Provider != model.PaymentProviderStripe {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		handleTenantStripeWebhook(c, merchant)
		return
	case "creem_webhook":
		if merchant.Provider != model.PaymentProviderCreem {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		handleTenantCreemWebhook(c, merchant)
		return
	case "waffo_webhook":
		if merchant.Provider != model.PaymentProviderWaffo {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		handleTenantWaffoWebhook(c, merchant)
		return
	case "waffo_pancake_webhook_test", "waffo_pancake_webhook_prod":
		if merchant.Provider != model.PaymentProviderWaffoPancake {
			c.String(http.StatusForbidden, "invalid provider")
			return
		}
		expectedEnv := "test"
		if operation == "waffo_pancake_webhook_prod" {
			expectedEnv = "prod"
		}
		handleTenantWaffoPancakeWebhook(c, merchant, expectedEnv)
		return
	}
	if merchant.Provider != model.PaymentProviderEpay {
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	cfg, err := model.ParseEpayMerchantConfig(merchant.Config)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Tenant payment callback invalid merchant config merchant_id=%d tenant_id=%d error=%q", merchant.ID, merchant.TenantID, err.Error()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	params, err := parseEpayCallbackParams(c)
	if err != nil || len(params) == 0 {
		logger.LogWarn(c.Request.Context(), common.LogText("Tenant payment callback invalid params merchant_id=%d tenant_id=%d client_ip=%s", merchant.ID, merchant.TenantID, c.ClientIP()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	client := buildEpayClientFromConfig(cfg)
	verifyInfo, ok, verifyErr := verifyEpayParams(client, params)
	if !ok {
		errText := "partner_or_signature_mismatch"
		if verifyErr != nil {
			errText = verifyErr.Error()
		}
		logger.LogWarn(c.Request.Context(), common.LogText("Tenant payment callback verification failed merchant_id=%d tenant_id=%d client_ip=%s error=%q", merchant.ID, merchant.TenantID, c.ClientIP(), errText))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	settleEpayCallback(c, verifyInfo, merchant.TenantID, merchant.ID, params["money"], false)
}

func EpayNotify(c *gin.Context) {
	if !isEpayWebhookEnabled() {
		logger.LogWarn(c.Request.Context(), common.LogText("Epay webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	params, err := parseEpayCallbackParams(c)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Epay webhook failed to parse form path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	if len(params) == 0 {
		logger.LogWarn(c.Request.Context(), common.LogText("Epay webhook params are empty path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}

	var verifiedMerchantID int
	client := GetEpayClient()
	verifyInfo, ok, verifyErr := verifyEpayParams(client, params)
	if !ok {
		if fallbackClient, fallbackMerchantID := resolveLegacyOrderFallbackClient(params["out_trade_no"]); fallbackClient != nil {
			verifyInfo, ok, verifyErr = verifyEpayParams(fallbackClient, params)
			if ok {
				verifiedMerchantID = fallbackMerchantID
			}
		}
	}
	if !ok {
		if verifyErr != nil {
			logger.LogWarn(c.Request.Context(), common.LogText("Epay webhook signature verification failed path=%q client_ip=%s verify_error=%q", c.Request.RequestURI, c.ClientIP(), verifyErr.Error()))
		} else {
			logger.LogWarn(c.Request.Context(), common.LogText("Epay webhook signature or partner verification failed path=%q client_ip=%s callback_pid=%q", c.Request.RequestURI, c.ClientIP(), params["pid"]))
		}
		_, _ = c.Writer.Write([]byte("fail"))
		return
	}
	settleEpayCallback(c, verifyInfo, 0, verifiedMerchantID, params["money"], true)
}

func RequestAmount(c *gin.Context) {
	var req AmountRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}

	tenantID, isDefault := resolveCatalogTenant(c)
	epaySettings, err := model.GetTenantEpaySettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment information has not been configured by administrator"))
		return
	}
	minTopup := getMinTopupForSettings(epaySettings)
	if req.Amount < minTopup {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": minTopup}))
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
	payMoney := getPayMoneyForSettings(req.Amount, group, epaySettings)
	if payMoney <= 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "success", "data": strconv.FormatFloat(payMoney, 'f', 2, 64)})
}

func GetUserTopUps(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	userId := c.GetInt("id")
	pageInfo := common.GetPageQuery(c)
	keyword := c.Query("keyword")

	var (
		topups []*model.TopUp
		total  int64
		err    error
	)
	if keyword != "" {
		topups, total, err = model.SearchUserTopUpsForTenant(tenantID, isDefault, userId, keyword, pageInfo)
	} else {
		topups, total, err = model.GetUserTopUpsForTenant(tenantID, isDefault, userId, pageInfo)
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}

	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(topups)
	common.ApiSuccess(c, pageInfo)
}

// GetAllTopUps 管理员获取当前租户的充值记录
func GetAllTopUps(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	pageInfo := common.GetPageQuery(c)
	keyword := c.Query("keyword")

	var (
		topups []*model.TopUp
		total  int64
		err    error
	)
	if keyword != "" {
		topups, total, err = model.SearchAllTopUpsForTenant(tenantID, isDefault, keyword, pageInfo)
	} else {
		topups, total, err = model.GetAllTopUpsForTenant(tenantID, isDefault, pageInfo)
	}
	if err != nil {
		common.ApiError(c, err)
		return
	}

	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(topups)
	common.ApiSuccess(c, pageInfo)
}

type AdminCompleteTopupRequest struct {
	TradeNo string `json:"trade_no"`
}

// AdminCompleteTopUp 管理员补单接口
func AdminCompleteTopUp(c *gin.Context) {
	var req AdminCompleteTopupRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.TradeNo == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	// 订单级互斥，防止并发补单
	LockOrder(req.TradeNo)
	defer UnlockOrder(req.TradeNo)

	tenantID, isDefault := resolveCatalogTenant(c)
	if err := model.ManualCompleteTopUpForTenant(tenantID, isDefault, req.TradeNo, c.ClientIP()); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}
