package model

import (
	"errors"
	"maps"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"gorm.io/gorm"
)

const (
	MerchantStatusActive  = 1
	MerchantStatusRotated = 2

	MerchantEnvLive    = "live"
	MerchantEnvSandbox = "sandbox"
)

// TenantPaymentMerchant binds a tenant's payment provider and environment to an
// active or historical (rotated) merchant configuration referenced by callbacks.
type TenantPaymentMerchant struct {
	ID          int    `json:"id"`
	TenantID    int    `json:"tenant_id" gorm:"not null;index:idx_tenant_payment_merchants_lookup,priority:1"`
	Provider    string `json:"provider" gorm:"type:varchar(50);not null;index:idx_tenant_payment_merchants_lookup,priority:2"`
	Environment string `json:"environment" gorm:"type:varchar(32);not null;default:'live';index:idx_tenant_payment_merchants_lookup,priority:3"`
	CallbackRef string `json:"callback_ref" gorm:"type:varchar(64);not null;uniqueIndex:uk_tenant_payment_merchant_callback_ref"`
	Config      string `json:"-" gorm:"type:text;not null"`
	Status      int    `json:"status" gorm:"not null;default:1"`
	CreatedAt   int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt   int64  `json:"updated_at" gorm:"bigint"`
}

func (TenantPaymentMerchant) TableName() string {
	return "tenant_payment_merchants"
}

// EpayMerchantConfig holds the credential and gateway parameters captured in a
// merchant binding so pending orders survive credential rotation.
type EpayMerchantConfig struct {
	PayAddress         string `json:"pay_address"`
	EpayId             string `json:"epay_id"`
	EpayKey            string `json:"epay_key,omitempty"`
	SignType           string `json:"sign_type"`
	MerchantPrivateKey string `json:"merchant_private_key,omitempty"`
	PlatformPublicKey  string `json:"platform_public_key,omitempty"`
}

// TenantEpaySettings holds the effective top-up and EPay configuration for one tenant.
type TenantEpaySettings struct {
	EpayMerchantConfig
	CustomCallbackAddress string
	Price                 float64
	MinTopUp              int
	PayMethods            []map[string]string
	TopUpLink             string
	TopupGroupRatio       map[string]float64
	AmountOptions         []int
	AmountDiscount        map[int]float64
}

func (s *TenantEpaySettings) IsEpayWebhookConfigured() bool {
	if s == nil || strings.TrimSpace(s.PayAddress) == "" || strings.TrimSpace(s.EpayId) == "" {
		return false
	}
	if strings.EqualFold(s.SignType, operation_setting.EpaySignTypeRSA) {
		return strings.TrimSpace(s.MerchantPrivateKey) != "" &&
			strings.TrimSpace(s.PlatformPublicKey) != ""
	}
	return strings.TrimSpace(s.EpayKey) != ""
}

func (s *TenantEpaySettings) IsEpayTopUpEnabled(complianceConfirmed bool) bool {
	if !complianceConfirmed || s == nil {
		return false
	}
	return s.IsEpayWebhookConfigured() && len(s.PayMethods) > 0
}

func (s *TenantEpaySettings) ContainsPayMethod(method string) bool {
	if s == nil {
		return false
	}
	for _, m := range s.PayMethods {
		if m["type"] == method {
			return true
		}
	}
	return false
}

func (s *TenantEpaySettings) TopupGroupRatioFor(group string) float64 {
	if s != nil {
		if ratio, ok := s.TopupGroupRatio[group]; ok {
			return ratio
		}
	}
	return 1
}

// MarshalEpayMerchantConfig serializes normalized EPay merchant settings for
// comparison and storage in TenantPaymentMerchant.Config.
func MarshalEpayMerchantConfig(cfg EpayMerchantConfig) (string, error) {
	if strings.TrimSpace(cfg.SignType) == "" {
		cfg.SignType = operation_setting.EpaySignTypeMD5
	}
	raw, err := common.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ParseEpayMerchantConfig deserializes TenantPaymentMerchant.Config into EpayMerchantConfig.
func ParseEpayMerchantConfig(raw string) (EpayMerchantConfig, error) {
	var cfg EpayMerchantConfig
	if err := common.UnmarshalJsonStr(raw, &cfg); err != nil {
		return EpayMerchantConfig{}, err
	}
	if strings.TrimSpace(cfg.SignType) == "" {
		cfg.SignType = operation_setting.EpaySignTypeMD5
	}
	return cfg, nil
}

// GetTenantEpaySettings resolves effective general top-up and EPay settings for
// the target tenant without leaking default-tenant overrides into other tenants.
func GetTenantEpaySettings(tenantID int, isDefault bool) (*TenantEpaySettings, error) {
	if isDefault || tenantID <= 0 {
		common.OptionMapRWMutex.RLock()
		payment := operation_setting.GetPaymentSetting()
		amountOpts := make([]int, len(payment.AmountOptions))
		copy(amountOpts, payment.AmountOptions)
		discount := maps.Clone(payment.AmountDiscount)
		if discount == nil {
			discount = map[int]float64{}
		}
		signType := payment.EpaySignType
		if strings.TrimSpace(signType) == "" {
			signType = operation_setting.EpaySignTypeMD5
		}
		topupRatios := common.DefaultTopupGroupRatioCopy()
		if rawRatio := common.TopupGroupRatio2JSONString(); rawRatio != "" {
			var parsed map[string]float64
			if err := common.UnmarshalJsonStr(rawRatio, &parsed); err == nil && parsed != nil {
				topupRatios = parsed
			}
		}
		settings := &TenantEpaySettings{
			EpayMerchantConfig: EpayMerchantConfig{
				PayAddress:         operation_setting.PayAddress,
				EpayId:             operation_setting.EpayId,
				EpayKey:            operation_setting.EpayKey,
				SignType:           signType,
				MerchantPrivateKey: payment.EpayMerchantPrivateKey,
				PlatformPublicKey:  payment.EpayPlatformPublicKey,
			},
			CustomCallbackAddress: operation_setting.CustomCallbackAddress,
			Price:                 operation_setting.Price,
			MinTopUp:              operation_setting.MinTopUp,
			PayMethods:            operation_setting.PayMethodsCopy(),
			TopUpLink:             common.TopUpLink,
			TopupGroupRatio:       topupRatios,
			AmountOptions:         amountOpts,
			AmountDiscount:        discount,
		}
		common.OptionMapRWMutex.RUnlock()
		return settings, nil
	}

	opts, err := TenantOptions(tenantID)
	if err != nil {
		return nil, err
	}
	settings := &TenantEpaySettings{
		EpayMerchantConfig: EpayMerchantConfig{
			PayAddress:         opts["PayAddress"],
			EpayId:             opts["EpayId"],
			EpayKey:            opts["EpayKey"],
			SignType:           operation_setting.EpaySignTypeMD5,
			MerchantPrivateKey: opts[operation_setting.EpayMerchantPrivateKeyOptionKey],
			PlatformPublicKey:  opts[operation_setting.EpayPlatformPublicKeyOptionKey],
		},
		CustomCallbackAddress: opts["CustomCallbackAddress"],
		Price:                 7.3,
		MinTopUp:              1,
		PayMethods:            operation_setting.DefaultPayMethodsCopy(),
		TopUpLink:             opts["TopUpLink"],
		TopupGroupRatio:       common.DefaultTopupGroupRatioCopy(),
		AmountOptions:         operation_setting.DefaultAmountOptionsCopy(),
		AmountDiscount:        map[int]float64{},
	}
	if v := strings.TrimSpace(opts[operation_setting.EpaySignTypeOptionKey]); v != "" {
		settings.SignType = v
	}
	if raw, ok := opts["Price"]; ok {
		if parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); parseErr == nil {
			settings.Price = parsed
		}
	}
	if raw, ok := opts["MinTopUp"]; ok {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil {
			settings.MinTopUp = parsed
		}
	}
	if raw, ok := opts["PayMethods"]; ok {
		methods := make([]map[string]string, 0)
		if err := common.UnmarshalJsonStr(raw, &methods); err == nil {
			settings.PayMethods = methods
		}
	}
	if raw, ok := opts["TopupGroupRatio"]; ok {
		var parsed map[string]float64
		if err := common.UnmarshalJsonStr(raw, &parsed); err == nil && parsed != nil {
			settings.TopupGroupRatio = parsed
		}
	}
	if raw, ok := opts["payment_setting.amount_options"]; ok && strings.TrimSpace(raw) != "" {
		var parsed []int
		if err := common.UnmarshalJsonStr(raw, &parsed); err == nil {
			settings.AmountOptions = parsed
		}
	}
	if raw, ok := opts["payment_setting.amount_discount"]; ok && strings.TrimSpace(raw) != "" {
		var parsed map[int]float64
		if err := common.UnmarshalJsonStr(raw, &parsed); err == nil && parsed != nil {
			settings.AmountDiscount = parsed
		}
	}
	return settings, nil
}

// EnsureActiveTenantPaymentMerchant returns the active merchant binding when
// its normalized config matches configJSON, or rotates the previous active row
// and creates a new binding with a fresh callback_ref.
func EnsureActiveTenantPaymentMerchant(tenantID int, provider, environment, configJSON string) (*TenantPaymentMerchant, error) {
	if tenantID <= 0 || strings.TrimSpace(provider) == "" {
		return nil, errors.New("tenant id and provider are required")
	}
	if strings.TrimSpace(environment) == "" {
		environment = MerchantEnvLive
	}
	var merchant *TenantPaymentMerchant
	err := DB.Transaction(func(tx *gorm.DB) error {
		var current TenantPaymentMerchant
		err := lockForUpdate(tx).
			Where("tenant_id = ? AND provider = ? AND environment = ? AND status = ?", tenantID, provider, environment, MerchantStatusActive).
			Order("id desc").
			First(&current).Error
		if err == nil {
			if current.Config == configJSON {
				merchant = &current
				return nil
			}
			now := common.GetTimestamp()
			if err := tx.Model(&TenantPaymentMerchant{}).
				Where("id = ?", current.ID).
				Updates(map[string]any{"status": MerchantStatusRotated, "updated_at": now}).Error; err != nil {
				return err
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		now := common.GetTimestamp()
		created := TenantPaymentMerchant{
			TenantID:    tenantID,
			Provider:    provider,
			Environment: environment,
			CallbackRef: "pm_" + common.GetRandomString(24),
			Config:      configJSON,
			Status:      MerchantStatusActive,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := tx.Create(&created).Error; err != nil {
			return err
		}
		merchant = &created
		return nil
	})
	if err != nil {
		return nil, err
	}
	return merchant, nil
}

func GetTenantPaymentMerchantByID(id int) (*TenantPaymentMerchant, error) {
	if id <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var merchant TenantPaymentMerchant
	if err := DB.First(&merchant, id).Error; err != nil {
		return nil, err
	}
	return &merchant, nil
}

func GetTenantPaymentMerchantByCallbackRef(callbackRef string) (*TenantPaymentMerchant, error) {
	trimmed := strings.TrimSpace(callbackRef)
	if trimmed == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var merchant TenantPaymentMerchant
	if err := DB.Where("callback_ref = ?", trimmed).First(&merchant).Error; err != nil {
		return nil, err
	}
	return &merchant, nil
}

func GetActiveTenantPaymentMerchant(tenantID int, provider, environment string) (*TenantPaymentMerchant, error) {
	if tenantID <= 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if strings.TrimSpace(environment) == "" {
		environment = MerchantEnvLive
	}
	var merchant TenantPaymentMerchant
	err := DB.Where("tenant_id = ? AND provider = ? AND environment = ? AND status = ?", tenantID, provider, environment, MerchantStatusActive).
		Order("id desc").
		First(&merchant).Error
	if err != nil {
		return nil, err
	}
	return &merchant, nil
}

// StripeMerchantConfig holds tenant Stripe gateway credentials captured into
// TenantPaymentMerchant bindings.
type StripeMerchantConfig struct {
	ApiSecret     string `json:"api_secret,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
	PriceId       string `json:"price_id"`
}

// TenantStripeSettings holds effective Stripe top-up settings for one tenant.
type TenantStripeSettings struct {
	StripeMerchantConfig
	UnitPrice             float64
	MinTopUp              int
	PromotionCodesEnabled bool
	TopupGroupRatio       map[string]float64
	AmountDiscount        map[int]float64
}

func (s *TenantStripeSettings) IsWebhookConfigured() bool {
	return s != nil && strings.TrimSpace(s.WebhookSecret) != ""
}

func (s *TenantStripeSettings) IsTopUpEnabled(complianceConfirmed bool) bool {
	if !complianceConfirmed || s == nil {
		return false
	}
	return strings.TrimSpace(s.ApiSecret) != "" &&
		strings.TrimSpace(s.WebhookSecret) != "" &&
		strings.TrimSpace(s.PriceId) != ""
}

func (s *TenantStripeSettings) TopupGroupRatioFor(group string) float64 {
	if s != nil {
		if ratio, ok := s.TopupGroupRatio[group]; ok {
			return ratio
		}
	}
	return 1
}

func MarshalStripeMerchantConfig(cfg StripeMerchantConfig) (string, error) {
	raw, err := common.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func ParseStripeMerchantConfig(raw string) (StripeMerchantConfig, error) {
	var cfg StripeMerchantConfig
	if err := common.UnmarshalJsonStr(raw, &cfg); err != nil {
		return StripeMerchantConfig{}, err
	}
	return cfg, nil
}

func GetTenantStripeSettings(tenantID int, isDefault bool) (*TenantStripeSettings, error) {
	if isDefault || tenantID <= 0 {
		epaySettings, _ := GetTenantEpaySettings(tenantID, true)
		common.OptionMapRWMutex.RLock()
		out := &TenantStripeSettings{
			StripeMerchantConfig: StripeMerchantConfig{
				ApiSecret:     setting.StripeApiSecret,
				WebhookSecret: setting.StripeWebhookSecret,
				PriceId:       setting.StripePriceId,
			},
			UnitPrice:             setting.StripeUnitPrice,
			MinTopUp:              setting.StripeMinTopUp,
			PromotionCodesEnabled: setting.StripePromotionCodesEnabled,
			TopupGroupRatio:       common.DefaultTopupGroupRatioCopy(),
			AmountDiscount:        map[int]float64{},
		}
		if epaySettings != nil {
			out.TopupGroupRatio = epaySettings.TopupGroupRatio
			out.AmountDiscount = epaySettings.AmountDiscount
		}
		common.OptionMapRWMutex.RUnlock()
		return out, nil
	}

	opts, err := TenantOptions(tenantID)
	if err != nil {
		return nil, err
	}
	epaySettings, err := GetTenantEpaySettings(tenantID, false)
	if err != nil {
		return nil, err
	}
	out := &TenantStripeSettings{
		StripeMerchantConfig: StripeMerchantConfig{
			ApiSecret:     opts["StripeApiSecret"],
			WebhookSecret: opts["StripeWebhookSecret"],
			PriceId:       opts["StripePriceId"],
		},
		UnitPrice:       8.0,
		MinTopUp:        1,
		TopupGroupRatio: epaySettings.TopupGroupRatio,
		AmountDiscount:  epaySettings.AmountDiscount,
	}
	if raw, ok := opts["StripeUnitPrice"]; ok {
		if parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); parseErr == nil {
			out.UnitPrice = parsed
		}
	}
	if raw, ok := opts["StripeMinTopUp"]; ok {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil {
			out.MinTopUp = parsed
		}
	}
	if raw, ok := opts["StripePromotionCodesEnabled"]; ok {
		if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			out.PromotionCodesEnabled = parsed
		}
	}
	return out, nil
}

// CreemMerchantConfig holds tenant Creem gateway credentials captured into
// TenantPaymentMerchant bindings.
type CreemMerchantConfig struct {
	ApiKey        string `json:"api_key,omitempty"`
	WebhookSecret string `json:"webhook_secret,omitempty"`
	TestMode      bool   `json:"test_mode"`
}

// TenantCreemSettings holds effective Creem top-up settings for one tenant.
type TenantCreemSettings struct {
	CreemMerchantConfig
	Products string
}

func (s *TenantCreemSettings) IsWebhookConfigured() bool {
	return s != nil && strings.TrimSpace(s.WebhookSecret) != ""
}

func (s *TenantCreemSettings) IsTopUpEnabled(complianceConfirmed bool) bool {
	if !complianceConfirmed || s == nil {
		return false
	}
	products := strings.TrimSpace(s.Products)
	return strings.TrimSpace(s.ApiKey) != "" && products != "" && products != "[]"
}

func (s *TenantCreemSettings) IsWebhookEnabled(complianceConfirmed bool) bool {
	return s.IsTopUpEnabled(complianceConfirmed) && s.IsWebhookConfigured()
}

func MarshalCreemMerchantConfig(cfg CreemMerchantConfig) (string, error) {
	raw, err := common.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func ParseCreemMerchantConfig(raw string) (CreemMerchantConfig, error) {
	var cfg CreemMerchantConfig
	if err := common.UnmarshalJsonStr(raw, &cfg); err != nil {
		return CreemMerchantConfig{}, err
	}
	return cfg, nil
}

func GetTenantCreemSettings(tenantID int, isDefault bool) (*TenantCreemSettings, error) {
	if isDefault || tenantID <= 0 {
		common.OptionMapRWMutex.RLock()
		out := &TenantCreemSettings{
			CreemMerchantConfig: CreemMerchantConfig{
				ApiKey:        setting.CreemApiKey,
				WebhookSecret: setting.CreemWebhookSecret,
				TestMode:      setting.CreemTestMode,
			},
			Products: setting.CreemProducts,
		}
		common.OptionMapRWMutex.RUnlock()
		return out, nil
	}

	opts, err := TenantOptions(tenantID)
	if err != nil {
		return nil, err
	}
	out := &TenantCreemSettings{
		CreemMerchantConfig: CreemMerchantConfig{
			ApiKey:        opts["CreemApiKey"],
			WebhookSecret: opts["CreemWebhookSecret"],
		},
		Products: "[]",
	}
	if raw, ok := opts["CreemProducts"]; ok && strings.TrimSpace(raw) != "" {
		out.Products = raw
	}
	if raw, ok := opts["CreemTestMode"]; ok {
		if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			out.TestMode = parsed
		}
	}
	return out, nil
}

// WaffoMerchantConfig captures the active environment's Waffo credentials for
// one TenantPaymentMerchant binding.
type WaffoMerchantConfig struct {
	Sandbox    bool   `json:"sandbox"`
	ApiKey     string `json:"api_key,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	PublicCert string `json:"public_cert,omitempty"`
	MerchantId string `json:"merchant_id,omitempty"`
	Currency   string `json:"currency,omitempty"`
}

// TenantWaffoSettings holds effective Waffo top-up settings for one tenant.
type TenantWaffoSettings struct {
	Enabled           bool
	Sandbox           bool
	ApiKey            string
	PrivateKey        string
	PublicCert        string
	SandboxApiKey     string
	SandboxPrivateKey string
	SandboxPublicCert string
	MerchantId        string
	NotifyUrl         string
	ReturnUrl         string
	Currency          string
	UnitPrice         float64
	MinTopUp          int
	PayMethods        []constant.WaffoPayMethod
	TopupGroupRatio   map[string]float64
	AmountDiscount    map[int]float64
}

func (s *TenantWaffoSettings) ActiveEnv() string {
	if s != nil && s.Sandbox {
		return MerchantEnvSandbox
	}
	return MerchantEnvLive
}

func (s *TenantWaffoSettings) ActiveMerchantConfig() WaffoMerchantConfig {
	if s == nil {
		return WaffoMerchantConfig{Currency: "USD"}
	}
	currency := strings.TrimSpace(s.Currency)
	if currency == "" {
		currency = "USD"
	}
	if s.Sandbox {
		return WaffoMerchantConfig{
			Sandbox:    true,
			ApiKey:     s.SandboxApiKey,
			PrivateKey: s.SandboxPrivateKey,
			PublicCert: s.SandboxPublicCert,
			MerchantId: s.MerchantId,
			Currency:   currency,
		}
	}
	return WaffoMerchantConfig{
		Sandbox:    false,
		ApiKey:     s.ApiKey,
		PrivateKey: s.PrivateKey,
		PublicCert: s.PublicCert,
		MerchantId: s.MerchantId,
		Currency:   currency,
	}
}

func (s *TenantWaffoSettings) IsWebhookConfigured() bool {
	if s == nil {
		return false
	}
	cfg := s.ActiveMerchantConfig()
	return strings.TrimSpace(cfg.ApiKey) != "" &&
		strings.TrimSpace(cfg.PrivateKey) != "" &&
		strings.TrimSpace(cfg.PublicCert) != ""
}

func (s *TenantWaffoSettings) IsTopUpEnabled(complianceConfirmed bool) bool {
	return complianceConfirmed && s != nil && s.Enabled && s.IsWebhookConfigured()
}

func (s *TenantWaffoSettings) TopupGroupRatioFor(group string) float64 {
	if s != nil {
		if ratio, ok := s.TopupGroupRatio[group]; ok {
			return ratio
		}
	}
	return 1
}

func MarshalWaffoMerchantConfig(cfg WaffoMerchantConfig) (string, error) {
	raw, err := common.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func ParseWaffoMerchantConfig(raw string) (WaffoMerchantConfig, error) {
	var cfg WaffoMerchantConfig
	if err := common.UnmarshalJsonStr(raw, &cfg); err != nil {
		return WaffoMerchantConfig{}, err
	}
	return cfg, nil
}

func copyDefaultWaffoPayMethodsList() []constant.WaffoPayMethod {
	cp := make([]constant.WaffoPayMethod, len(constant.DefaultWaffoPayMethods))
	copy(cp, constant.DefaultWaffoPayMethods)
	return cp
}

func GetTenantWaffoSettings(tenantID int, isDefault bool) (*TenantWaffoSettings, error) {
	if isDefault || tenantID <= 0 {
		epaySettings, _ := GetTenantEpaySettings(tenantID, true)
		payMethods := setting.GetWaffoPayMethods()
		common.OptionMapRWMutex.RLock()
		out := &TenantWaffoSettings{
			Enabled:           setting.WaffoEnabled,
			Sandbox:           setting.WaffoSandbox,
			ApiKey:            setting.WaffoApiKey,
			PrivateKey:        setting.WaffoPrivateKey,
			PublicCert:        setting.WaffoPublicCert,
			SandboxApiKey:     setting.WaffoSandboxApiKey,
			SandboxPrivateKey: setting.WaffoSandboxPrivateKey,
			SandboxPublicCert: setting.WaffoSandboxPublicCert,
			MerchantId:        setting.WaffoMerchantId,
			NotifyUrl:         setting.WaffoNotifyUrl,
			ReturnUrl:         setting.WaffoReturnUrl,
			Currency:          setting.WaffoCurrency,
			UnitPrice:         setting.WaffoUnitPrice,
			MinTopUp:          setting.WaffoMinTopUp,
			PayMethods:        payMethods,
			TopupGroupRatio:   common.DefaultTopupGroupRatioCopy(),
			AmountDiscount:    map[int]float64{},
		}
		if strings.TrimSpace(out.Currency) == "" {
			out.Currency = "USD"
		}
		if epaySettings != nil {
			out.TopupGroupRatio = epaySettings.TopupGroupRatio
			out.AmountDiscount = epaySettings.AmountDiscount
		}
		common.OptionMapRWMutex.RUnlock()
		return out, nil
	}

	opts, err := TenantOptions(tenantID)
	if err != nil {
		return nil, err
	}
	epaySettings, err := GetTenantEpaySettings(tenantID, false)
	if err != nil {
		return nil, err
	}
	out := &TenantWaffoSettings{
		ApiKey:            opts["WaffoApiKey"],
		PrivateKey:        opts["WaffoPrivateKey"],
		PublicCert:        opts["WaffoPublicCert"],
		SandboxApiKey:     opts["WaffoSandboxApiKey"],
		SandboxPrivateKey: opts["WaffoSandboxPrivateKey"],
		SandboxPublicCert: opts["WaffoSandboxPublicCert"],
		MerchantId:        opts["WaffoMerchantId"],
		NotifyUrl:         opts["WaffoNotifyUrl"],
		ReturnUrl:         opts["WaffoReturnUrl"],
		Currency:          "USD",
		UnitPrice:         1.0,
		MinTopUp:          1,
		PayMethods:        copyDefaultWaffoPayMethodsList(),
		TopupGroupRatio:   epaySettings.TopupGroupRatio,
		AmountDiscount:    epaySettings.AmountDiscount,
	}
	if cur := strings.TrimSpace(opts["WaffoCurrency"]); cur != "" {
		out.Currency = cur
	}
	if raw, ok := opts["WaffoEnabled"]; ok {
		if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			out.Enabled = parsed
		}
	}
	if raw, ok := opts["WaffoSandbox"]; ok {
		if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			out.Sandbox = parsed
		}
	}
	if raw, ok := opts["WaffoUnitPrice"]; ok {
		if parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); parseErr == nil {
			out.UnitPrice = parsed
		}
	}
	if raw, ok := opts["WaffoMinTopUp"]; ok {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil {
			out.MinTopUp = parsed
		}
	}
	if raw, ok := opts["WaffoPayMethods"]; ok && strings.TrimSpace(raw) != "" {
		var methods []constant.WaffoPayMethod
		if err := common.UnmarshalJsonStr(raw, &methods); err == nil {
			out.PayMethods = methods
		}
	}
	return out, nil
}

// WaffoPancakeMerchantConfig captures tenant Waffo Pancake credentials for
// TenantPaymentMerchant bindings.
type WaffoPancakeMerchantConfig struct {
	MerchantID string `json:"merchant_id,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
	StoreID    string `json:"store_id,omitempty"`
	ProductID  string `json:"product_id,omitempty"`
	ReturnURL  string `json:"return_url,omitempty"`
}

// TenantWaffoPancakeSettings holds effective Waffo Pancake top-up settings
// for one tenant.
type TenantWaffoPancakeSettings struct {
	WaffoPancakeMerchantConfig
	UnitPrice       float64
	MinTopUp        int
	TopupGroupRatio map[string]float64
	AmountDiscount  map[int]float64
}

func (s *TenantWaffoPancakeSettings) IsTopUpEnabled(complianceConfirmed bool) bool {
	if !complianceConfirmed || s == nil {
		return false
	}
	return strings.TrimSpace(s.MerchantID) != "" &&
		strings.TrimSpace(s.PrivateKey) != "" &&
		strings.TrimSpace(s.ProductID) != ""
}

func (s *TenantWaffoPancakeSettings) TopupGroupRatioFor(group string) float64 {
	if s != nil {
		if ratio, ok := s.TopupGroupRatio[group]; ok {
			return ratio
		}
	}
	return 1
}

func MarshalWaffoPancakeMerchantConfig(cfg WaffoPancakeMerchantConfig) (string, error) {
	raw, err := common.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func ParseWaffoPancakeMerchantConfig(raw string) (WaffoPancakeMerchantConfig, error) {
	var cfg WaffoPancakeMerchantConfig
	if err := common.UnmarshalJsonStr(raw, &cfg); err != nil {
		return WaffoPancakeMerchantConfig{}, err
	}
	return cfg, nil
}

func GetTenantWaffoPancakeSettings(tenantID int, isDefault bool) (*TenantWaffoPancakeSettings, error) {
	if isDefault || tenantID <= 0 {
		epaySettings, _ := GetTenantEpaySettings(tenantID, true)
		common.OptionMapRWMutex.RLock()
		out := &TenantWaffoPancakeSettings{
			WaffoPancakeMerchantConfig: WaffoPancakeMerchantConfig{
				MerchantID: setting.WaffoPancakeMerchantID,
				PrivateKey: setting.WaffoPancakePrivateKey,
				StoreID:    setting.WaffoPancakeStoreID,
				ProductID:  setting.WaffoPancakeProductID,
				ReturnURL:  setting.WaffoPancakeReturnURL,
			},
			UnitPrice:       setting.WaffoPancakeUnitPrice,
			MinTopUp:        setting.WaffoPancakeMinTopUp,
			TopupGroupRatio: common.DefaultTopupGroupRatioCopy(),
			AmountDiscount:  map[int]float64{},
		}
		if epaySettings != nil {
			out.TopupGroupRatio = epaySettings.TopupGroupRatio
			out.AmountDiscount = epaySettings.AmountDiscount
		}
		common.OptionMapRWMutex.RUnlock()
		return out, nil
	}

	opts, err := TenantOptions(tenantID)
	if err != nil {
		return nil, err
	}
	epaySettings, err := GetTenantEpaySettings(tenantID, false)
	if err != nil {
		return nil, err
	}
	out := &TenantWaffoPancakeSettings{
		WaffoPancakeMerchantConfig: WaffoPancakeMerchantConfig{
			MerchantID: opts["WaffoPancakeMerchantID"],
			PrivateKey: opts["WaffoPancakePrivateKey"],
			StoreID:    opts["WaffoPancakeStoreID"],
			ProductID:  opts["WaffoPancakeProductID"],
			ReturnURL:  opts["WaffoPancakeReturnURL"],
		},
		UnitPrice:       1.0,
		MinTopUp:        1,
		TopupGroupRatio: epaySettings.TopupGroupRatio,
		AmountDiscount:  epaySettings.AmountDiscount,
	}
	if raw, ok := opts["WaffoPancakeUnitPrice"]; ok {
		if parsed, parseErr := strconv.ParseFloat(strings.TrimSpace(raw), 64); parseErr == nil {
			out.UnitPrice = parsed
		}
	}
	if raw, ok := opts["WaffoPancakeMinTopUp"]; ok {
		if parsed, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil {
			out.MinTopUp = parsed
		}
	}
	return out, nil
}
