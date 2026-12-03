package controller

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/thanhpk/randstr"
)

const CreemSignatureHeader = "creem-signature"

var creemAdaptor = &CreemAdaptor{}

type creemCheckoutCreatorFunc func(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *CreemProduct, email string, username string) (string, error)

var creemCheckoutCreator creemCheckoutCreatorFunc = defaultCreemCheckoutCreator

// SetCreemCheckoutCreatorForTest swaps creemCheckoutCreator during tests and returns a cleanup callback.
func SetCreemCheckoutCreatorForTest(fn func(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *CreemProduct, email string, username string) (string, error)) func() {
	prev := creemCheckoutCreator
	creemCheckoutCreator = fn
	return func() {
		creemCheckoutCreator = prev
	}
}

// 生成HMAC-SHA256签名
func generateCreemSignature(payload string, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

func verifyCreemSignatureForMode(payload string, signature string, secret string, testMode bool) bool {
	if secret == "" {
		logger.LogWarn(context.Background(), common.LogText("Creem webhook secret is not configured test_mode=%t signature=%q body=%q", testMode, signature, payload))
		if testMode {
			logger.LogInfo(context.Background(), common.LogText("Creem webhook signature check skipped reason=test_mode signature=%q body=%q", signature, payload))
			return true
		}
		return false
	}

	expectedSignature := generateCreemSignature(payload, secret)
	return hmac.Equal([]byte(signature), []byte(expectedSignature))
}

// 验证Creem webhook签名
func verifyCreemSignature(payload string, signature string, secret string) bool {
	return verifyCreemSignatureForMode(payload, signature, secret, setting.CreemTestMode)
}

type CreemPayRequest struct {
	ProductId     string `json:"product_id"`
	PaymentMethod string `json:"payment_method"`
}

type CreemProduct struct {
	ProductId string  `json:"productId"`
	Name      string  `json:"name"`
	Price     float64 `json:"price"`
	Currency  string  `json:"currency"`
	Quota     int64   `json:"quota"`
}

type CreemAdaptor struct {
}

func (*CreemAdaptor) RequestPay(c *gin.Context, req *CreemPayRequest) {
	if req.PaymentMethod != model.PaymentMethodCreem {
		paymentError(c, common.NewMessage("Unsupported payment channel"))
		return
	}

	if req.ProductId == "" {
		paymentError(c, common.NewMessage("Please select a product"))
		return
	}

	tenantID, isDefault := resolveCatalogTenant(c)
	creemSettings, err := model.GetTenantCreemSettings(tenantID, isDefault)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem failed to load tenant settings tenant_id=%d user_id=%d error=%q", tenantID, c.GetInt("id"), err.Error()))
		paymentError(c, common.NewMessage("Product configuration error"))
		return
	}

	// 解析产品列表
	var products []CreemProduct
	err = common.UnmarshalJsonStr(creemSettings.Products, &products)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem failed to parse product config tenant_id=%d user_id=%d error=%q", tenantID, c.GetInt("id"), err.Error()))
		paymentError(c, common.NewMessage("Product configuration error"))
		return
	}

	// 查找对应的产品
	var selectedProduct *CreemProduct
	for _, product := range products {
		if product.ProductId == req.ProductId {
			selectedProduct = &product
			break
		}
	}

	if selectedProduct == nil {
		paymentError(c, common.NewMessage("Product does not exist"))
		return
	}

	id := c.GetInt("id")
	if rejectInvalidCreditedQuotaForTenant(c, tenantID, isDefault, id, decimal.NewFromInt(selectedProduct.Quota)) {
		return
	}

	if strings.TrimSpace(creemSettings.ApiKey) == "" {
		logger.LogError(c.Request.Context(), common.LogText("Creem API key is not configured tenant_id=%d user_id=%d", tenantID, id))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	user, err := model.GetUserById(id, false)
	if err != nil || user == nil {
		paymentError(c, common.NewMessage("User does not exist"))
		return
	}

	var merchantID int
	if tenantID > 0 {
		env := model.MerchantEnvLive
		if creemSettings.TestMode {
			env = model.MerchantEnvSandbox
		}
		cfgJSON, marshalErr := model.MarshalCreemMerchantConfig(creemSettings.CreemMerchantConfig)
		if marshalErr != nil {
			paymentError(c, common.NewMessage("Product configuration error"))
			return
		}
		merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(tenantID, model.PaymentProviderCreem, env, cfgJSON)
		if merchantErr != nil {
			paymentError(c, common.NewMessage("Failed to create order"))
			return
		}
		merchantID = merchant.ID
	}

	// 生成唯一的订单引用ID
	reference := fmt.Sprintf("creem-api-ref-%d-%d-%s", user.Id, time.Now().UnixMilli(), randstr.String(4))
	referenceId := "ref_" + common.Sha1([]byte(reference))

	// 先创建订单记录，使用产品配置的金额和充值额度
	topUp := &model.TopUp{
		TenantID:          tenantID,
		PaymentMerchantID: merchantID,
		UserId:            id,
		Amount:            selectedProduct.Quota, // 充值额度
		Money:             selectedProduct.Price, // 支付金额
		TradeNo:           referenceId,
		PaymentMethod:     model.PaymentMethodCreem,
		PaymentProvider:   model.PaymentProviderCreem,
		CreateTime:        time.Now().Unix(),
		Status:            common.TopUpStatusPending,
	}
	err = topUp.Insert()
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem failed to create top-up order tenant_id=%d user_id=%d trade_no=%s product_id=%s error=%q", tenantID, id, referenceId, selectedProduct.ProductId, err.Error()))
		paymentError(c, common.NewMessage("Failed to create order"))
		return
	}

	// 创建支付链接，传入用户邮箱
	checkoutUrl, err := genCreemLinkForConfig(c.Request.Context(), creemSettings, referenceId, selectedProduct, user.Email, user.Username)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem failed to create payment link tenant_id=%d user_id=%d trade_no=%s product_id=%s error=%q", tenantID, id, referenceId, selectedProduct.ProductId, err.Error()))
		paymentError(c, common.NewMessage("Failed to start payment"))
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem top-up order created tenant_id=%d merchant_id=%d user_id=%d trade_no=%s product_id=%s product_name=%q quota=%d money=%.2f", tenantID, merchantID, id, referenceId, selectedProduct.ProductId, selectedProduct.Name, selectedProduct.Quota, selectedProduct.Price))

	c.JSON(http.StatusOK, gin.H{
		"message": "success",
		"data": gin.H{
			"checkout_url": checkoutUrl,
			"order_id":     referenceId,
		},
	})
}

func RequestCreemPay(c *gin.Context) {
	var req CreemPayRequest

	// 读取body内容用于打印，同时保留原始数据供后续使用
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem failed to read payment request error=%q", err.Error()))
		c.JSON(http.StatusOK, gin.H{"message": "error", "data": "read query error"})
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem payment request received user_id=%d body=%q", c.GetInt("id"), string(bodyBytes)))

	// 重新设置body供后续的ShouldBindJSON使用
	c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))

	err = c.ShouldBindJSON(&req)
	if err != nil {
		paymentError(c, common.NewMessage("Invalid parameters"))
		return
	}
	creemAdaptor.RequestPay(c, &req)
}

// 新的Creem Webhook结构体，匹配实际的webhook数据格式
type CreemWebhookEvent struct {
	Id        string `json:"id"`
	EventType string `json:"eventType"`
	CreatedAt int64  `json:"created_at"`
	Object    struct {
		Id        string `json:"id"`
		Object    string `json:"object"`
		RequestId string `json:"request_id"`
		Order     struct {
			Object      string `json:"object"`
			Id          string `json:"id"`
			Customer    string `json:"customer"`
			Product     string `json:"product"`
			Amount      int    `json:"amount"`
			Currency    string `json:"currency"`
			SubTotal    int    `json:"sub_total"`
			TaxAmount   int    `json:"tax_amount"`
			AmountDue   int    `json:"amount_due"`
			AmountPaid  int    `json:"amount_paid"`
			Status      string `json:"status"`
			Type        string `json:"type"`
			Transaction string `json:"transaction"`
			CreatedAt   string `json:"created_at"`
			UpdatedAt   string `json:"updated_at"`
			Mode        string `json:"mode"`
		} `json:"order"`
		Product struct {
			Id                string  `json:"id"`
			Object            string  `json:"object"`
			Name              string  `json:"name"`
			Description       string  `json:"description"`
			Price             int     `json:"price"`
			Currency          string  `json:"currency"`
			BillingType       string  `json:"billing_type"`
			BillingPeriod     string  `json:"billing_period"`
			Status            string  `json:"status"`
			TaxMode           string  `json:"tax_mode"`
			TaxCategory       string  `json:"tax_category"`
			DefaultSuccessUrl *string `json:"default_success_url"`
			CreatedAt         string  `json:"created_at"`
			UpdatedAt         string  `json:"updated_at"`
			Mode              string  `json:"mode"`
		} `json:"product"`
		Units    int `json:"units"`
		Customer struct {
			Id        string `json:"id"`
			Object    string `json:"object"`
			Email     string `json:"email"`
			Name      string `json:"name"`
			Country   string `json:"country"`
			CreatedAt string `json:"created_at"`
			UpdatedAt string `json:"updated_at"`
			Mode      string `json:"mode"`
		} `json:"customer"`
		Status   string            `json:"status"`
		Metadata map[string]string `json:"metadata"`
		Mode     string            `json:"mode"`
	} `json:"object"`
}

func resolveLegacyCreemFallbackConfig(payload []byte) (model.CreemMerchantConfig, int, bool) {
	var event CreemWebhookEvent
	if err := common.Unmarshal(payload, &event); err != nil {
		return model.CreemMerchantConfig{}, 0, false
	}
	refID := strings.TrimSpace(event.Object.RequestId)
	if refID == "" || model.DB == nil {
		return model.CreemMerchantConfig{}, 0, false
	}
	topUp := model.GetTopUpByTradeNo(refID)
	if topUp == nil || topUp.PaymentMerchantID <= 0 || topUp.PaymentProvider != model.PaymentProviderCreem {
		return model.CreemMerchantConfig{}, 0, false
	}
	defaultID, isDefault := model.ResolveTenantFilterTarget(model.DB, topUp.TenantID)
	if !isDefault && !(topUp.TenantID == 0 || (defaultID > 0 && topUp.TenantID == defaultID)) {
		return model.CreemMerchantConfig{}, 0, false
	}
	if topUp.TenantID > 0 && defaultID > 0 && topUp.TenantID != defaultID {
		return model.CreemMerchantConfig{}, 0, false
	}
	merchant, err := model.GetTenantPaymentMerchantByID(topUp.PaymentMerchantID)
	if err != nil || merchant.Provider != model.PaymentProviderCreem {
		return model.CreemMerchantConfig{}, 0, false
	}
	if merchant.Status != model.MerchantStatusActive && merchant.Status != model.MerchantStatusRotated {
		return model.CreemMerchantConfig{}, 0, false
	}
	cfg, err := model.ParseCreemMerchantConfig(merchant.Config)
	if err != nil {
		return model.CreemMerchantConfig{}, 0, false
	}
	if !cfg.TestMode && strings.TrimSpace(cfg.WebhookSecret) == "" {
		return model.CreemMerchantConfig{}, 0, false
	}
	return cfg, merchant.ID, true
}

func handleTenantCreemWebhook(c *gin.Context, merchant *model.TenantPaymentMerchant) {
	ctx := c.Request.Context()
	cfg, err := model.ParseCreemMerchantConfig(merchant.Config)
	if err != nil {
		logger.LogWarn(ctx, common.LogText("Tenant Creem webhook invalid merchant config merchant_id=%d tenant_id=%d", merchant.ID, merchant.TenantID))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	if !cfg.TestMode && strings.TrimSpace(cfg.WebhookSecret) == "" {
		logger.LogWarn(ctx, common.LogText("Tenant Creem webhook missing secret in live mode merchant_id=%d tenant_id=%d", merchant.ID, merchant.TenantID))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(ctx, common.LogText("Tenant Creem webhook failed to read request body merchant_id=%d error=%q", merchant.ID, err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	signature := c.GetHeader(CreemSignatureHeader)
	if signature == "" {
		logger.LogWarn(ctx, common.LogText("Tenant Creem webhook missing signature merchant_id=%d tenant_id=%d client_ip=%s", merchant.ID, merchant.TenantID, c.ClientIP()))
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	if !verifyCreemSignatureForMode(string(bodyBytes), signature, cfg.WebhookSecret, cfg.TestMode) {
		logger.LogWarn(ctx, common.LogText("Tenant Creem webhook signature verification failed merchant_id=%d tenant_id=%d client_ip=%s", merchant.ID, merchant.TenantID, c.ClientIP()))
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	var webhookEvent CreemWebhookEvent
	if err := common.Unmarshal(bodyBytes, &webhookEvent); err != nil {
		logger.LogError(ctx, common.LogText("Tenant Creem webhook failed to parse path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	switch webhookEvent.EventType {
	case "checkout.completed":
		handleCheckoutCompletedForScope(c, &webhookEvent, merchant.TenantID, merchant.ID, false)
	default:
		logger.LogInfo(ctx, common.LogText("Tenant Creem webhook ignored event tenant_id=%d merchant_id=%d event_type=%s event_id=%s", merchant.TenantID, merchant.ID, webhookEvent.EventType, webhookEvent.Id))
		c.Status(http.StatusOK)
	}
}

func CreemWebhook(c *gin.Context) {
	if !isCreemWebhookEnabled() {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem webhook rejected reason=webhook_disabled path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))
		c.AbortWithStatus(http.StatusForbidden)
		return
	}

	// 读取body内容用于打印，同时保留原始数据供后续使用
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem webhook failed to read request body path=%q client_ip=%s error=%q", c.Request.RequestURI, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	// 获取签名头
	signature := c.GetHeader(CreemSignatureHeader)
	logger.LogInfo(c.Request.Context(), common.LogText("Creem webhook received request path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, string(bodyBytes)))
	if signature == "" {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem webhook missing signature path=%q client_ip=%s body=%q", c.Request.RequestURI, c.ClientIP(), string(bodyBytes)))
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	var verifiedMerchantID int
	verified := verifyCreemSignatureForMode(string(bodyBytes), signature, setting.CreemWebhookSecret, setting.CreemTestMode)
	if !verified {
		if fallbackCfg, fallbackMerchantID, ok := resolveLegacyCreemFallbackConfig(bodyBytes); ok {
			if verifyCreemSignatureForMode(string(bodyBytes), signature, fallbackCfg.WebhookSecret, fallbackCfg.TestMode) {
				verified = true
				verifiedMerchantID = fallbackMerchantID
			}
		}
	}
	if !verified {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem webhook signature verification failed path=%q client_ip=%s signature=%q body=%q", c.Request.RequestURI, c.ClientIP(), signature, string(bodyBytes)))
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem webhook signature verified path=%q client_ip=%s", c.Request.RequestURI, c.ClientIP()))

	// 解析新格式的webhook数据
	var webhookEvent CreemWebhookEvent
	if err := common.Unmarshal(bodyBytes, &webhookEvent); err != nil {
		logger.LogError(c.Request.Context(), common.LogText("Creem webhook failed to parse path=%q client_ip=%s error=%q body=%q", c.Request.RequestURI, c.ClientIP(), err.Error(), string(bodyBytes)))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem webhook parsed event_type=%s event_id=%s request_id=%s order_id=%s order_status=%s", webhookEvent.EventType, webhookEvent.Id, webhookEvent.Object.RequestId, webhookEvent.Object.Order.Id, webhookEvent.Object.Order.Status))

	// 根据事件类型处理不同的webhook
	switch webhookEvent.EventType {
	case "checkout.completed":
		handleCheckoutCompletedForScope(c, &webhookEvent, 0, verifiedMerchantID, true)
	default:
		logger.LogInfo(c.Request.Context(), common.LogText("Creem webhook ignored event event_type=%s event_id=%s", webhookEvent.EventType, webhookEvent.Id))
		c.Status(http.StatusOK)
	}
}

// 处理支付完成事件
func handleCheckoutCompleted(c *gin.Context, event *CreemWebhookEvent) {
	handleCheckoutCompletedForScope(c, event, 0, 0, true)
}

func handleCheckoutCompletedForScope(c *gin.Context, event *CreemWebhookEvent, expectedTenantID int, expectedMerchantID int, legacyCallback bool) {
	// 验证订单状态
	if event.Object.Order.Status != "paid" {
		logger.LogInfo(c.Request.Context(), common.LogText("Creem order not paid, ignored request_id=%s order_id=%s order_status=%s", event.Object.RequestId, event.Object.Order.Id, event.Object.Order.Status))
		c.Status(http.StatusOK)
		return
	}

	// 获取引用ID（这是我们创建订单时传递的request_id）
	referenceId := event.Object.RequestId
	if referenceId == "" {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem webhook missing request_id event_id=%s order_id=%s", event.Id, event.Object.Order.Id))
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}

	// Try complete subscription order first.
	LockOrder(referenceId)
	defer UnlockOrder(referenceId)
	if err := model.CompleteSubscriptionOrderForScope(referenceId, common.GetJsonString(event), model.PaymentProviderCreem, "", expectedTenantID, expectedMerchantID, legacyCallback); err == nil {
		logger.LogInfo(c.Request.Context(), common.LogText("Creem subscription order processed tenant_id=%d merchant_id=%d trade_no=%s creem_order_id=%s", expectedTenantID, expectedMerchantID, referenceId, event.Object.Order.Id))
		c.Status(http.StatusOK)
		return
	} else if !errors.Is(err, model.ErrSubscriptionOrderNotFound) {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			logger.LogWarn(c.Request.Context(), common.LogText("Creem subscription order rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", referenceId, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		logger.LogError(c.Request.Context(), common.LogText("Creem subscription order processing failed trade_no=%s creem_order_id=%s error=%q", referenceId, event.Object.Order.Id, err.Error()))
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}

	// 验证订单类型，目前只处理一次性付款（充值）
	if event.Object.Order.Type != "onetime" {
		logger.LogInfo(c.Request.Context(), common.LogText("Creem order type not supported, ignored request_id=%s creem_order_id=%s order_type=%s", referenceId, event.Object.Order.Id, event.Object.Order.Type))
		c.Status(http.StatusOK)
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem payment completed callback trade_no=%s creem_order_id=%s amount_paid=%d currency=%s product_name=%q customer_email=%q customer_name=%q", referenceId, event.Object.Order.Id, event.Object.Order.AmountPaid, event.Object.Order.Currency, event.Object.Product.Name, event.Object.Customer.Email, event.Object.Customer.Name))

	// 处理充值，传入客户邮箱和姓名信息
	customerEmail := event.Object.Customer.Email
	customerName := event.Object.Customer.Name

	// 防护性检查，确保邮箱和姓名不为空字符串
	if customerEmail == "" {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem callback customer email is empty trade_no=%s creem_order_id=%s", referenceId, event.Object.Order.Id))
	}
	if customerName == "" {
		logger.LogWarn(c.Request.Context(), common.LogText("Creem callback customer name is empty trade_no=%s creem_order_id=%s", referenceId, event.Object.Order.Id))
	}

	alreadyDone, err := model.RechargeCreemWithVerification(referenceId, customerEmail, customerName, c.ClientIP(), expectedTenantID, expectedMerchantID, legacyCallback)
	if err != nil {
		if errors.Is(err, model.ErrPaymentTenantMismatch) || errors.Is(err, model.ErrPaymentMerchantMismatch) {
			logger.LogWarn(c.Request.Context(), common.LogText("Creem top-up rejected trade_no=%s tenant_id=%d merchant_id=%d reason=%q client_ip=%s", referenceId, expectedTenantID, expectedMerchantID, err.Error(), c.ClientIP()))
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if errors.Is(err, model.ErrTopUpNotFound) {
			logger.LogWarn(c.Request.Context(), common.LogText("Creem top-up order not found trade_no=%s creem_order_id=%s", referenceId, event.Object.Order.Id))
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		logger.LogError(c.Request.Context(), common.LogText("Creem top-up processing failed trade_no=%s creem_order_id=%s client_ip=%s error=%q", referenceId, event.Object.Order.Id, c.ClientIP(), err.Error()))
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	if alreadyDone {
		logger.LogInfo(c.Request.Context(), common.LogText("Creem top-up order already completed, ignored trade_no=%s creem_order_id=%s", referenceId, event.Object.Order.Id))
		c.Status(http.StatusOK)
		return
	}

	logger.LogInfo(c.Request.Context(), common.LogText("Creem top-up succeeded tenant_id=%d trade_no=%s creem_order_id=%s client_ip=%s", expectedTenantID, referenceId, event.Object.Order.Id, c.ClientIP()))
	c.Status(http.StatusOK)
}

type CreemCheckoutRequest struct {
	ProductId string `json:"product_id"`
	RequestId string `json:"request_id"`
	Customer  struct {
		Email string `json:"email"`
	} `json:"customer"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

type CreemCheckoutResponse struct {
	CheckoutUrl string `json:"checkout_url"`
	Id          string `json:"id"`
}

func genCreemLink(ctx context.Context, referenceId string, product *CreemProduct, email string, username string) (string, error) {
	cfg := &model.TenantCreemSettings{
		CreemMerchantConfig: model.CreemMerchantConfig{
			ApiKey:        setting.CreemApiKey,
			WebhookSecret: setting.CreemWebhookSecret,
			TestMode:      setting.CreemTestMode,
		},
		Products: setting.CreemProducts,
	}
	return genCreemLinkForConfig(ctx, cfg, referenceId, product, email, username)
}

func genCreemLinkForConfig(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *CreemProduct, email string, username string) (string, error) {
	return creemCheckoutCreator(ctx, cfg, referenceId, product, email, username)
}

func defaultCreemCheckoutCreator(ctx context.Context, cfg *model.TenantCreemSettings, referenceId string, product *CreemProduct, email string, username string) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.ApiKey) == "" {
		return "", errors.New("Creem API key is not configured")
	}

	// 根据测试模式选择 API 端点
	apiUrl := "https://api.creem.io/v1/checkouts"
	if cfg.TestMode {
		apiUrl = "https://test-api.creem.io/v1/checkouts"
		logger.LogInfo(ctx, common.LogText("Creem using test environment api_url=%s", apiUrl))
	}

	// 构建请求数据，确保包含用户邮箱
	requestData := CreemCheckoutRequest{
		ProductId: product.ProductId,
		RequestId: referenceId, // 这个作为订单ID传递给Creem
		Customer: struct {
			Email string `json:"email"`
		}{
			Email: email, // 用户邮箱会在支付页面预填充
		},
		Metadata: map[string]string{
			"username":     username,
			"reference_id": referenceId,
			"product_name": product.Name,
			"quota":        fmt.Sprintf("%d", product.Quota),
		},
	}

	// 序列化请求数据
	jsonData, err := common.Marshal(requestData)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request data: %v", err)
	}

	// 创建 HTTP 请求
	req, err := http.NewRequest("POST", apiUrl, bytes.NewBuffer(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create HTTP request: %v", err)
	}

	// 设置请求头
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", cfg.ApiKey)

	logger.LogInfo(ctx, common.LogText("Creem payment request sent api_url=%s product_id=%s email=%q trade_no=%s", apiUrl, product.ProductId, email, referenceId))

	// 发送请求
	client := &http.Client{
		Timeout: 30 * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to send HTTP request: %v", err)
	}
	defer resp.Body.Close()

	// 读取响应
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %v", err)
	}

	logger.LogInfo(ctx, common.LogText("Creem API response received trade_no=%s status_code=%d body=%q", referenceId, resp.StatusCode, string(body)))

	// 检查响应状态
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("Creem API http status %d ", resp.StatusCode)
	}
	// 解析响应
	var checkoutResp CreemCheckoutResponse
	err = common.Unmarshal(body, &checkoutResp)
	if err != nil {
		return "", fmt.Errorf("failed to parse response: %v", err)
	}

	if checkoutResp.CheckoutUrl == "" {
		return "", fmt.Errorf("Creem API resp no checkout url ")
	}

	logger.LogInfo(ctx, common.LogText("Creem payment link created trade_no=%s response_id=%s checkout_url=%q", referenceId, checkoutResp.Id, checkoutResp.CheckoutUrl))
	return checkoutResp.CheckoutUrl, nil
}
