package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/thanhpk/randstr"
	waffo "github.com/waffo-com/waffo-go"
	"github.com/waffo-com/waffo-go/config"
	"github.com/waffo-com/waffo-go/core"
	"github.com/waffo-com/waffo-go/types/order"
)

type waffoOrderCreatorFunc func(ctx context.Context, cfg model.WaffoMerchantConfig, params *order.CreateOrderParams) (string, error)

var waffoOrderCreator waffoOrderCreatorFunc = defaultWaffoOrderCreator

// SetWaffoOrderCreatorForTest swaps waffoOrderCreator during tests and returns a cleanup callback.
func SetWaffoOrderCreatorForTest(fn waffoOrderCreatorFunc) func() {
	prev := waffoOrderCreator
	waffoOrderCreator = fn
	return func() {
		waffoOrderCreator = prev
	}
}

func getWaffoSDK() (*waffo.Waffo, error) {
	settings, err := model.GetTenantWaffoSettings(0, true)
	if err != nil {
		return nil, err
	}
	return getWaffoSDKForConfig(settings.ActiveMerchantConfig())
}

func getWaffoSDKForConfig(cfg model.WaffoMerchantConfig) (*waffo.Waffo, error) {
	env := config.Production
	if cfg.Sandbox {
		env = config.Sandbox
	}
	builder := config.NewConfigBuilder().
		APIKey(cfg.ApiKey).
		PrivateKey(cfg.PrivateKey).
		WaffoPublicKey(cfg.PublicCert).
		Environment(env)
	if cfg.MerchantId != "" {
		builder = builder.MerchantID(cfg.MerchantId)
	}
	sdkCfg, err := builder.Build()
	if err != nil {
		return nil, err
	}
	return waffo.New(sdkCfg), nil
}

func defaultWaffoOrderCreator(ctx context.Context, cfg model.WaffoMerchantConfig, params *order.CreateOrderParams) (string, error) {
	sdk, err := getWaffoSDKForConfig(cfg)
	if err != nil {
		return "", fmt.Errorf("init waffo sdk: %w", err)
	}
	resp, err := sdk.Order().Create(ctx, params, nil)
	if err != nil {
		return "", err
	}
	if !resp.IsSuccess() {
		return "", fmt.Errorf("waffo order rejected code=%s message=%s", resp.Code, resp.Message)
	}
	orderData := resp.GetData()
	paymentUrl := orderData.FetchRedirectURL()
	if paymentUrl == "" {
		paymentUrl = orderData.OrderAction
	}
	return paymentUrl, nil
}

func getWaffoUserEmail(user *model.User) string {
	return fmt.Sprintf("%d@examples.com", user.Id)
}

func getWaffoCurrencyForSettings(settings *model.TenantWaffoSettings) string {
	if settings != nil && strings.TrimSpace(settings.Currency) != "" {
		return strings.TrimSpace(settings.Currency)
	}
	return "USD"
}

func buildWaffoTopUpGoodsInfo(amount int64) *order.GoodsInfo {
	appName := strings.TrimSpace(common.SystemName)
	if appName == "" {
		appName = "New API"
	}
	return &order.GoodsInfo{
		GoodsName: fmt.Sprintf("Recharge %d credits", amount),
		AppName:   appName,
	}
}

// zeroDecimalCurrencies 零小数位币种，金额不能带小数点
var zeroDecimalCurrencies = map[string]bool{
	"IDR": true, "JPY": true, "KRW": true, "VND": true,
}

func formatWaffoAmount(amount float64, currency string) string {
	if zeroDecimalCurrencies[currency] {
		return fmt.Sprintf("%.0f", amount)
	}
	return fmt.Sprintf("%.2f", amount)
}

// getWaffoPayMoney converts the user-facing amount to USD for Waffo payment.
// Waffo only accepts USD, so this function handles the conversion from different
// display types (USD/CNY/TOKENS) to the actual USD amount to charge.
func getWaffoPayMoney(amount float64, group string) float64 {
	settings, err := model.GetTenantWaffoSettings(0, true)
	if err != nil {
		return getWaffoPayMoneyForSettings(amount, group, &model.TenantWaffoSettings{
			UnitPrice: setting.WaffoUnitPrice,
		})
	}
	return getWaffoPayMoneyForSettings(amount, group, settings)
}

func getWaffoPayMoneyForSettings(amount float64, group string, settings *model.TenantWaffoSettings) float64 {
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
		if ds, ok := settings.AmountDiscount[int(originalAmount)]; ok && ds > 0 {
			discount = ds
		}
	}
	unitPrice := setting.WaffoUnitPrice
	if settings != nil {
		unitPrice = settings.UnitPrice
	}
	return amount * unitPrice * topupGroupRatio * discount
}

type WaffoPayRequest struct {
	Amount         int64  `json:"amount"`
	PayMethodIndex *int   `json:"pay_method_index"` // 服务端支付方式列表的索引，nil 表示由 Waffo 自动选择
	PayMethodType  string `json:"pay_method_type"`  // Deprecated: 兼容旧前端，优先使用 pay_method_index
	PayMethodName  string `json:"pay_method_name"`  // Deprecated: 兼容旧前端，优先使用 pay_method_index
}

func RequestWaffoAmount(c *gin.Context) {
	var req WaffoPayRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}

	tenantID, isDefault := resolveCatalogTenant(c)
	waffoSettings, err := model.GetTenantWaffoSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment configuration error"))
		return
	}

	waffoMinTopup := int64(waffoSettings.MinTopUp)
	if req.Amount < waffoMinTopup {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": waffoMinTopup}))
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

	payMoney := getWaffoPayMoneyForSettings(float64(req.Amount), group, waffoSettings)
	if payMoney <= 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "success", "data": strconv.FormatFloat(payMoney, 'f', 2, 64)})
}

// RequestWaffoPay 创建 Waffo 支付订单
func RequestWaffoPay(c *gin.Context) {
	tenantID, isDefault := resolveCatalogTenant(c)
	waffoSettings, err := model.GetTenantWaffoSettings(tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Payment configuration error"))
		return
	}
	if !waffoSettings.Enabled || !operation_setting.IsPaymentComplianceConfirmed() {
		paymentError(c, common.NewMessage("Waffo payment is not enabled"))
		return
	}

	var req WaffoPayRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	waffoMinTopup := int64(waffoSettings.MinTopUp)
	if req.Amount < waffoMinTopup {
		paymentError(c, common.NewMessage("Top-up amount cannot be less than {{min}}", map[string]any{"min": waffoMinTopup}))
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

	// 从服务端配置查找支付方式，客户端只传索引或旧字段
	var resolvedPayMethodType, resolvedPayMethodName string
	methods := waffoSettings.PayMethods
	if req.PayMethodIndex != nil {
		// 新协议：按索引查找
		idx := *req.PayMethodIndex
		if idx < 0 || idx >= len(methods) {
			logger.LogWarn(c.Request.Context(), common.LogText("Waffo invalid payment method index tenant_id=%d user_id=%d pay_method_index=%d method_count=%d", tenantID, id, idx, len(methods)))
			paymentError(c, common.NewMessage("Unsupported payment method"))
			return
		}
		resolvedPayMethodType = methods[idx].PayMethodType
		resolvedPayMethodName = methods[idx].PayMethodName
	} else if req.PayMethodType != "" {
		// 兼容旧前端：验证客户端传的值在服务端列表中
		valid := false
		for _, m := range methods {
			if m.PayMethodType == req.PayMethodType && m.PayMethodName == req.PayMethodName {
				valid = true
				resolvedPayMethodType = m.PayMethodType
				resolvedPayMethodName = m.PayMethodName
				break
			}
		}
		if !valid {
			logger.LogWarn(c.Request.Context(), common.LogText("Waffo invalid payment method tenant_id=%d user_id=%d pay_method_type=%s pay_method_name=%q", tenantID, id, req.PayMethodType, req.PayMethodName))
			paymentError(c, common.NewMessage("Unsupported payment method"))
			return
		}
	}
	// resolvedPayMethodType/Name 为空时，Waffo 自动选择支付方式

	group, err := resolveUserGroupForTopUp(c, id, tenantID, isDefault)
	if err != nil {
		paymentError(c, common.NewMessage("Failed to get the user group"))
		return
	}
	payMoney := getWaffoPayMoneyForSettings(float64(req.Amount), group, waffoSettings)
	if payMoney < 0.01 {
		paymentError(c, common.NewMessage("Payment amount is too low"))
		return
	}

	merchantCfg := waffoSettings.ActiveMerchantConfig()
	if !waffoSettings.IsWebhookConfigured() {
		paymentError(c, common.NewMessage("Payment configuration error"))
		return
	}
	var merchantID int
	var callbackRef string
	if tenantID > 0 {
		cfgJSON, marshalErr := model.MarshalWaffoMerchantConfig(merchantCfg)
		if marshalErr != nil {
			paymentError(c, common.NewMessage("Payment configuration error"))
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderWaffo, waffoSettings.ActiveEnv(), cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
		callbackRef = merchant.CallbackRef
	}

	// 生成唯一订单号，paymentRequestId 与 merchantOrderId 保持一致，简化追踪
	merchantOrderId := fmt.Sprintf("WAFFO-%d-%d-%s", id, time.Now().UnixMilli(), randstr.String(6))
	paymentRequestId := merchantOrderId

	// Token 模式下归一化 Amount（存等价美元/CNY 数量，避免 RechargeWaffo 双重放大）
	amount := req.Amount
	if operation_setting.GetQuotaDisplayType() == operation_setting.QuotaDisplayTypeTokens {
		amount = max(int64(float64(req.Amount)/common.QuotaPerUnit), 1)
	}

	// 创建本地订单
	topUp := &model.TopUp{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            id,
		Amount:            amount,
		Money:             payMoney,
		TradeNo:           merchantOrderId,
		PaymentMethod:     model.PaymentMethodWaffo,
		PaymentProvider:   model.PaymentProviderWaffo,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	if err := topUp.Insert(); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo failed to create top-up order tenant_id=%d user_id=%d trade_no=%s amount=%d error=%q", tenantID, id, merchantOrderId, req.Amount, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}

	callbackAddr := strings.TrimRight(service.GetCallbackAddress(), "/")
	notifyPath := "/api/waffo/webhook"
	if !isDefault && callbackRef != "" {
		notifyPath = fmt.Sprintf("/api/payment/callback/%s/waffo_webhook", url.PathEscape(callbackRef))
	}
	notifyUrl := callbackAddr + notifyPath
	if strings.TrimSpace(waffoSettings.NotifyUrl) != "" {
		notifyUrl = strings.TrimSpace(waffoSettings.NotifyUrl)
	}
	returnUrl := tenantPaymentReturnPath(c, "/wallet?show_history=true")
	if strings.TrimSpace(waffoSettings.ReturnUrl) != "" {
		returnUrl = strings.TrimSpace(waffoSettings.ReturnUrl)
	}

	currency := getWaffoCurrencyForSettings(waffoSettings)
	goodsInfo := buildWaffoTopUpGoodsInfo(req.Amount)
	createParams := &order.CreateOrderParams{
		PaymentRequestID: paymentRequestId,
		MerchantOrderID:  merchantOrderId,
		OrderAmount:      formatWaffoAmount(payMoney, currency),
		OrderCurrency:    currency,
		OrderDescription: goodsInfo.GoodsName,
		OrderRequestedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		NotifyURL:        notifyUrl,
		MerchantInfo: &order.MerchantInfo{
			MerchantID: merchantCfg.MerchantId,
		},
		UserInfo: &order.UserInfo{
			UserID:       strconv.Itoa(user.Id),
			UserEmail:    getWaffoUserEmail(user),
			UserTerminal: "WEB",
		},
		PaymentInfo: &order.PaymentInfo{
			ProductName:   "ONE_TIME_PAYMENT",
			PayMethodType: resolvedPayMethodType,
			PayMethodName: resolvedPayMethodName,
		},
		GoodsInfo:          goodsInfo,
		SuccessRedirectURL: returnUrl,
		FailedRedirectURL:  returnUrl,
	}
	paymentUrl, err := waffoOrderCreator(c.Request.Context(), merchantCfg, createParams)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo failed to create order tenant_id=%d user_id=%d trade_no=%s error=%q", tenantID, id, merchantOrderId, err.Error()))
		topUp.Status = common.TopUpStatusFailed
		_ = topUp.Update()
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Waffo top-up order created tenant_id=%d merchant_id=%d user_id=%d trade_no=%s amount=%d money=%.2f pay_method_type=%s pay_method_name=%q", tenantID, merchantID, id, merchantOrderId, req.Amount, payMoney, resolvedPayMethodType, resolvedPayMethodName))

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"payment_url": paymentUrl,
			"order_id":    merchantOrderId,
		},
	})
}

// webhookPayloadWithSubInfo 扩展 PAYMENT_NOTIFICATION，包含 SDK 未定义的 subscriptionInfo 字段
type webhookPayloadWithSubInfo struct {
	EventType string `json:"eventType"`
	Result    struct {
		core.PaymentNotificationResult
		SubscriptionInfo *webhookSubscriptionInfo `json:"subscriptionInfo,omitempty"`
	} `json:"result"`
}

type webhookSubscriptionInfo struct {
	Period              string `json:"period,omitempty"`
	MerchantRequest     string `json:"merchantRequest,omitempty"`
	SubscriptionID      string `json:"subscriptionId,omitempty"`
	SubscriptionRequest string `json:"subscriptionRequest,omitempty"`
}

func resolveLegacyWaffoFallbackConfig(bodyBytes []byte) (model.WaffoMerchantConfig, int, bool) {
	var payload webhookPayloadWithSubInfo
	if err := common.Unmarshal(bodyBytes, &payload); err != nil {
		return model.WaffoMerchantConfig{}, 0, false
	}
	tradeNo := strings.TrimSpace(payload.Result.MerchantOrderID)
	if tradeNo == "" || model.DB == nil {
		return model.WaffoMerchantConfig{}, 0, false
	}
	topUp := model.GetTopUpByTradeNo(tradeNo)
	if topUp == nil || topUp.PaymentMerchantID <= 0 || topUp.PaymentProvider != model.PaymentProviderWaffo {
		return model.WaffoMerchantConfig{}, 0, false
	}
	defaultID, _ := model.ResolveTenantFilterTarget(model.DB, 0)
	if topUp.TenantID > 0 && topUp.TenantID != defaultID {
		return model.WaffoMerchantConfig{}, 0, false
	}
	merchant, err := model.GetTenantPaymentMerchantByID(topUp.PaymentMerchantID)
	if err != nil || merchant.Provider != model.PaymentProviderWaffo {
		return model.WaffoMerchantConfig{}, 0, false
	}
	if merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated {
		return model.WaffoMerchantConfig{}, 0, false
	}
	cfg, err := model.ParseWaffoMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.PrivateKey) == "" || strings.TrimSpace(cfg.PublicCert) == "" {
		return model.WaffoMerchantConfig{}, 0, false
	}
	return cfg, merchant.ID, true
}

func handleTenantWaffoWebhook(c *gin.Context, merchant *model.TenantPaymentMerchant) {
	ctx := c.Request.Context()
	cfg, err := model.ParseWaffoMerchantConfig(merchant.Config)
	if err != nil || strings.TrimSpace(cfg.ApiKey) == "" || strings.TrimSpace(cfg.PrivateKey) == "" || strings.TrimSpace(cfg.PublicCert) == "" {
		logger.LogWarn(ctx, common.LogText("Tenant Waffo webhook invalid merchant config merchant_id=%d tenant_id=%d", merchant.ID, merchant.TenantID))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if (merchant.Environment == model.MerchantEnvSandbox) != cfg.Sandbox {
		logger.LogWarn(ctx, common.LogText("Tenant Waffo webhook environment mismatch merchant_id=%d tenant_id=%d env=%s sandbox=%t", merchant.ID, merchant.TenantID, merchant.Environment, cfg.Sandbox))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Tenant Waffo webhook failed to read request body merchant_id=%d error=%q", merchant.ID, err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	sdk, err := getWaffoSDKForConfig(cfg)
	if err != nil {
		logger.LogError(ctx, common.LogText("Tenant Waffo webhook SDK initialization failed merchant_id=%d error=%q", merchant.ID, err.Error()))
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	wh := sdk.Webhook()
	bodyStr := string(bodyBytes)
	signature := c.GetHeader("X-SIGNATURE")
	if !wh.VerifySignature(bodyStr, signature) {
		logger.LogWarn(ctx, common.LogText("Tenant Waffo webhook signature verification failed merchant_id=%d tenant_id=%d client_ip=%s", merchant.ID, merchant.TenantID, c.ClientIP()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	processWaffoWebhookBody(c, wh, bodyBytes, merchant.TenantID, merchant.ID, false)
}

// WaffoWebhook 处理 Waffo 回调通知（支付/退款/订阅）
func WaffoWebhook(c *gin.Context) {
	if !isWaffoWebhookEnabled() {
		logger.LogWarn(c.Request.Context(), common.LogText("Waffo webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo webhook failed to read request body path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	sdk, err := getWaffoSDK()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo webhook SDK initialization failed path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	wh := sdk.Webhook()
	bodyStr := string(bodyBytes)
	signature := c.GetHeader("X-SIGNATURE")
	logger.LogInfo(c.Request.Context(), common.LogText("Waffo webhook received request path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, bodyStr))

	var verifiedMerchantID int
	verified := wh.VerifySignature(bodyStr, signature)
	if !verified {
		if fallbackCfg, fallbackMerchantID, ok := resolveLegacyWaffoFallbackConfig(bodyBytes); ok {
			if fallbackSDK, sdkErr := getWaffoSDKForConfig(fallbackCfg); sdkErr == nil {
				fallbackWH := fallbackSDK.Webhook()
				if fallbackWH.VerifySignature(bodyStr, signature) {
					verified = true
					verifiedMerchantID = fallbackMerchantID
					wh = fallbackWH
				}
			}
		}
	}

	// 验证请求签名
	if !verified {
		logger.LogWarn(c.Request.Context(), common.LogText("Waffo webhook signature verification failed path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, bodyStr))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	processWaffoWebhookBody(c, wh, bodyBytes, 0, verifiedMerchantID, true)
}

func processWaffoWebhookBody(c *gin.Context, wh *core.WebhookHandler, bodyBytes []byte, expectedTenantID int, expectedMerchantID int, legacyCallback bool) {
	bodyStr := string(bodyBytes)
	var event core.WebhookEvent
	if err := common.Unmarshal(bodyBytes, &event); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Waffo webhook failed to parse path=%q client_ip=%s error=%q body=%q", c.Request.RequestURI, c.ClientIP(), err.Error(), bodyStr))
		sendWaffoWebhookResponse(c, wh, false, "invalid payload")
		return
	}

	switch event.EventType {
	case core.EventPayment:
		// 解析为扩展类型，区分普通支付和订阅支付
		var payload webhookPayloadWithSubInfo
		if err := common.Unmarshal(bodyBytes, &payload); err != nil {
			logger.LogError(c.Request.Context(), common.LogText("Waffo failed to parse payment callback payload event_type=%s client_ip=%s error=%q body=%q", event.EventType, c.ClientIP(), err.Error(), bodyStr))
			sendWaffoWebhookResponse(c, wh, false, "invalid payment payload")
			return
		}
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo webhook verified and parsed tenant_id=%d merchant_id=%d event_type=%s merchant_order_id=%s order_status=%s client_ip=%s", expectedTenantID, expectedMerchantID, event.EventType, payload.Result.MerchantOrderID, payload.Result.OrderStatus, c.ClientIP()))
		handleWaffoPaymentForScope(c, wh, &payload.Result.PaymentNotificationResult, expectedTenantID, expectedMerchantID, legacyCallback)
	default:
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo webhook ignored event event_type=%s client_ip=%s", event.EventType, c.ClientIP()))
		sendWaffoWebhookResponse(c, wh, true, "")
	}
}

// handleWaffoPayment 处理支付完成通知
func handleWaffoPayment(c *gin.Context, wh *core.WebhookHandler, result *core.PaymentNotificationResult) {
	handleWaffoPaymentForScope(c, wh, result, 0, 0, true)
}

func handleWaffoPaymentForScope(c *gin.Context, wh *core.WebhookHandler, result *core.PaymentNotificationResult, expectedTenantID int, expectedMerchantID int, legacyCallback bool) {
	if result.OrderStatus != "PAY_SUCCESS" {
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo order not successful, top-up skipped trade_no=%s order_status=%s client_ip=%s", result.MerchantOrderID, result.OrderStatus, c.ClientIP()))
		// 终态失败订单标记为 failed，避免永远停在 pending
		if result.MerchantOrderID != "" {
			if err := model.UpdatePendingTopUpStatusForScope(result.MerchantOrderID, model.PaymentProviderWaffo, common.TopUpStatusFailed, expectedTenantID, expectedMerchantID, legacyCallback); err != nil {
				if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
					logger.LogWarn(c.Request.Context(), common.LogText("Waffo failed status rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q", result.MerchantOrderID, expectedTenantID, expectedMerchantID, err.Error()))
					sendWaffoWebhookResponse(c, wh, false, err.Error())
					return
				}
				if !errors.Is(err, model.ErrTopUpNotFound) && !errors.Is(err, model.ErrTopUpStatusInvalid) {
					logger.LogError(c.Request.Context(), common.LogText("Waffo failed to mark order as failed trade_no=%s error=%q", result.MerchantOrderID, err.Error()))
				}
			}
		}
		sendWaffoWebhookResponse(c, wh, true, "")
		return
	}

	merchantOrderId := result.MerchantOrderID

	LockOrder(merchantOrderId)
	defer UnlockOrder(merchantOrderId)

	alreadyDone, err := model.RechargeWaffoWithVerification(merchantOrderId, c.ClientIP(), expectedTenantID, expectedMerchantID, legacyCallback)
	if err != nil {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			logger.LogWarn(c.Request.Context(), common.LogText("Waffo top-up rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", merchantOrderId, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
		} else {
			logger.LogError(c.Request.Context(), common.LogText("Waffo top-up processing failed trade_no=%s client_ip=%s error=%q", merchantOrderId, c.ClientIP(), err.Error()))
		}
		sendWaffoWebhookResponse(c, wh, false, err.Error())
		return
	}
	if alreadyDone {
		logger.LogInfo(c.Request.Context(), common.LogText("Waffo duplicate webhook ignored trade_no=%s client_ip=%s", merchantOrderId, c.ClientIP()))
		sendWaffoWebhookResponse(c, wh, true, "")
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Waffo top-up succeeded tenant_id=%d trade_no=%s client_ip=%s", expectedTenantID, merchantOrderId, c.ClientIP()))
	sendWaffoWebhookResponse(c, wh, true, "")
}

// sendWaffoWebhookResponse 发送签名响应
func sendWaffoWebhookResponse(c *gin.Context, wh *core.WebhookHandler, success bool, msg string) {
	var body, sig string
	if success {
		body, sig = wh.BuildSuccessResponse()
	} else {
		body, sig = wh.BuildFailedResponse(msg)
	}
	c.Header("X-SIGNATURE", sig)
	c.Data(http.StatusOK, "application/json", []byte(body))
}
