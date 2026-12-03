package controller

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
)

var completionRatioMetaOptionKeys = []string{
	"ModelPrice",
	"ModelRatio",
	"CompletionRatio",
	"CacheRatio",
	"CreateCacheRatio",
	"ImageRatio",
	"AudioRatio",
	"AudioCompletionRatio",
}

func isPaymentComplianceOptionKey(key string) bool {
	return strings.HasPrefix(key, "payment_setting.compliance_")
}

func isPositiveOptionValue(value string) bool {
	intValue, err := strconv.Atoi(strings.TrimSpace(value))
	if err == nil {
		return intValue > 0
	}
	floatValue, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	return err == nil && floatValue > 0
}

func collectModelNamesFromOptionValue(raw string, modelNames map[string]struct{}) {
	if strings.TrimSpace(raw) == "" {
		return
	}

	var parsed map[string]any
	if err := common.UnmarshalJsonStr(raw, &parsed); err != nil {
		return
	}

	for modelName := range parsed {
		modelNames[modelName] = struct{}{}
	}
}

func buildCompletionRatioMetaValue(optionValues map[string]string) string {
	modelNames := make(map[string]struct{})
	for _, key := range completionRatioMetaOptionKeys {
		collectModelNamesFromOptionValue(optionValues[key], modelNames)
	}

	meta := make(map[string]ratio_setting.CompletionRatioInfo, len(modelNames))
	for modelName := range modelNames {
		meta[modelName] = ratio_setting.GetCompletionRatioInfo(modelName)
	}

	jsonBytes, err := common.Marshal(meta)
	if err != nil {
		return "{}"
	}
	return string(jsonBytes)
}

func isSensitiveOptionKey(key string) bool {
	return strings.HasSuffix(key, "Token") ||
		strings.HasSuffix(key, "Secret") ||
		strings.HasSuffix(key, "Key") ||
		strings.HasSuffix(key, "secret") ||
		strings.HasSuffix(key, "api_key") ||
		strings.HasSuffix(key, "private_key")
}

func GetOptions(c *gin.Context) {
	if raw, ok := c.Get("tenant_scope"); ok {
		scope := raw.(middleware.TenantScope)
		values, err := model.TenantOptions(scope.Tenant.ID)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusInternalServerError, err)
			return
		}
		options := make([]*model.Option, 0, len(values)+4)
		for key, value := range values {
			if isSensitiveOptionKey(key) {
				continue
			}
			options = append(options, &model.Option{Key: key, Value: value})
		}
		pancakeSettings, err := model.GetTenantWaffoPancakeSettings(scope.Tenant.ID, false)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusInternalServerError, err)
			return
		}
		callbackBase := ""
		if pancakeSettings.MerchantID != "" && pancakeSettings.PrivateKey != "" && pancakeSettings.StoreID != "" && pancakeSettings.ProductID != "" {
			config, configErr := model.MarshalWaffoPancakeMerchantConfig(pancakeSettings.WaffoPancakeMerchantConfig)
			if configErr != nil {
				common.ApiErrorStatus(c, http.StatusInternalServerError, configErr)
				return
			}
			merchant, merchantErr := model.EnsureActiveTenantPaymentMerchant(scope.Tenant.ID, model.PaymentProviderWaffoPancake, model.MerchantEnvLive, config)
			if merchantErr != nil {
				common.ApiErrorStatus(c, http.StatusInternalServerError, merchantErr)
				return
			}
			callbackBase = strings.TrimRight(service.GetCallbackAddress(), "/") + "/api/payment/callback/" + merchant.CallbackRef + "/waffo_pancake_webhook_"
		}
		for _, env := range []string{"test", "prod"} {
			callbackURL := ""
			if callbackBase != "" {
				callbackURL = callbackBase + env
			}
			options = append(options, &model.Option{Key: "WaffoPancakeWebhookURL_" + env, Value: callbackURL})
		}
		// Payment compliance terms are confirmed once at the platform level;
		// expose read-only status so tenant payment settings reflect availability.
		paymentSetting := operation_setting.GetPaymentSetting()
		options = append(options,
			&model.Option{Key: "payment_setting.compliance_confirmed", Value: strconv.FormatBool(paymentSetting.ComplianceConfirmed)},
			&model.Option{Key: "payment_setting.compliance_terms_version", Value: paymentSetting.ComplianceTermsVersion},
			&model.Option{Key: "payment_setting.compliance_confirmed_at", Value: strconv.FormatInt(paymentSetting.ComplianceConfirmedAt, 10)},
			&model.Option{Key: "payment_setting.compliance_confirmed_by", Value: strconv.Itoa(paymentSetting.ComplianceConfirmedBy)},
		)
		common.ApiSuccess(c, options)
		return
	}

	platformOnly := c.Query("scope") == "platform"
	defaultTenantValues := map[string]string{}
	if !platformOnly {
		var tenant model.Tenant
		if err := model.DB.Where("slug = ?", "default").First(&tenant).Error; err != nil {
			common.ApiErrorStatus(c, http.StatusInternalServerError, err)
			return
		}
		values, err := model.TenantOptions(tenant.ID)
		if err != nil {
			common.ApiErrorStatus(c, http.StatusInternalServerError, err)
			return
		}
		defaultTenantValues = values
	}
	var options []*model.Option
	optionValues := make(map[string]string)
	common.OptionMapRWMutex.Lock()
	for k, v := range common.OptionMap {
		if model.IsTenantOptionKey(k) {
			if platformOnly {
				continue
			}
			// The unscoped legacy entry serves platform settings together with
			// the default tenant's business settings.
			v = defaultTenantValues[k]
		}
		if k == "theme.frontend" || k == "billing_setting.billing_mode" || k == "billing_setting.billing_expr" || k == "ResendKeyConfigured" {
			continue
		}
		value := common.Interface2String(v)
		if isSensitiveOptionKey(k) {
			continue
		}
		options = append(options, &model.Option{
			Key:   k,
			Value: value,
		})
		if slices.Contains(completionRatioMetaOptionKeys, k) {
			optionValues[k] = value
		}
	}
	options = append(options, &model.Option{
		Key: "ResendKeyConfigured", Value: strconv.FormatBool(strings.TrimSpace(common.OptionMap["ResendApiKey"]) != ""),
	})
	common.OptionMapRWMutex.Unlock()
	// Display the same effective expressions used by pricing and settlement,
	// including built-in defaults absent from persisted administrator options.
	for key, values := range map[string]map[string]string{
		"billing_setting.billing_mode": billing_setting.GetBillingModeCopy(),
		"billing_setting.billing_expr": billing_setting.GetBillingExprCopy(),
	} {
		encoded, err := common.Marshal(values)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
			return
		}
		options = append(options, &model.Option{Key: key, Value: string(encoded)})
	}
	options = append(options, &model.Option{
		Key:   "CompletionRatioMeta",
		Value: buildCompletionRatioMetaValue(optionValues),
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    options,
	})
}

type OptionUpdateRequest struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

func UpdatePasskeyDomains(c *gin.Context) {
	var request struct {
		RPID                *string `json:"rp_id"`
		LegacyRPIDs         *string `json:"legacy_rp_ids"`
		Origins             *string `json:"origins"`
		Preview             bool    `json:"preview"`
		RemovalConfirmation string  `json:"removal_confirmation"`
	}
	if err := common.DecodeJson(c.Request.Body, &request); err != nil || request.RPID == nil || request.LegacyRPIDs == nil || request.Origins == nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	change, err := model.UpdatePasskeyDomainOptions(map[string]string{
		"passkey.rp_id": *request.RPID, "passkey.legacy_rp_ids": *request.LegacyRPIDs, "passkey.origins": *request.Origins,
	}, request.Preview, request.RemovalConfirmation)
	if err != nil {
		writePasskeyDomainSettingsError(c, err)
		if !request.Preview {
			recordPasskeyDomainAudit(c, change, request.RemovalConfirmation != "", err)
		}
		return
	}
	if !request.Preview {
		recordPasskeyDomainAudit(c, change, request.RemovalConfirmation != "", nil)
	}
	common.ApiSuccess(c, change)
}

func writePasskeyDomainSettingsError(c *gin.Context, err error) {
	var removal *model.PasskeyDomainRemovalError
	if errors.As(err, &removal) {
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Review the affected Passkeys and confirm the domain removal. If the settings or impact have changed, confirmation is required again."), gin.H{
			"code": "PASSKEY_RP_ID_REMOVAL_CONFIRMATION_REQUIRED",
			"data": removal.Change,
		})
		return
	}
	if errors.Is(err, system_setting.ErrPasskeyRPIDInvalid) {
		writeSecurityOperationError(c, err)
		return
	}
	common.ApiError(c, err)
}

func optionStringValue(raw any) string {
	switch value := raw.(type) {
	case bool:
		return common.Interface2String(value)
	case float64:
		return common.Interface2String(value)
	case int:
		return common.Interface2String(value)
	default:
		return fmt.Sprintf("%v", value)
	}
}

func confirmRewardCompliance(c *gin.Context, key, value string) bool {
	if key != "QuotaForInviter" && key != "QuotaForInvitee" {
		return true
	}
	if isPositiveOptionValue(value) && !operation_setting.IsPaymentComplianceConfirmed() {
		common.ApiErrorT(c, "Payment, redemption, subscription, and invitation reward features are disabled. The administrator must confirm compliance terms before enabling them.")
		return false
	}
	return true
}

func UpdateOption(c *gin.Context) {
	var option OptionUpdateRequest
	err := common.DecodeJson(c.Request.Body, &option)
	if err != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	value := optionStringValue(option.Value)
	platformScope := c.Query("scope") == "platform"
	if raw, ok := c.Get("tenant_scope"); ok {
		scope := raw.(middleware.TenantScope)
		if platformScope || !model.IsTenantOptionKey(option.Key) {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		if !confirmRewardCompliance(c, option.Key, value) {
			return
		}
		if !validateBillingOptionInput(c, option.Key, value, scope.Tenant.ID, scope.Tenant.Slug == "default") {
			return
		}
		if err := model.UpdateTenantOption(scope.Tenant.ID, option.Key, value); err != nil {
			common.ApiError(c, err)
			return
		}
		// The admin write audit middleware records the operator, key and tenant.
		common.ApiSuccess(c, nil)
		return
	}
	if model.IsTenantOptionKey(option.Key) {
		if platformScope {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
		if !confirmRewardCompliance(c, option.Key, value) {
			return
		}
		if !validateBillingOptionInput(c, option.Key, value, 0, true) {
			return
		}
		if err := model.UpdateDefaultTenantOption(option.Key, value); err != nil {
			common.ApiError(c, err)
			return
		}
		common.ApiSuccess(c, nil)
		return
	}
	option.Value = value
	switch option.Key {
	case "GitHubOAuthEnabled":
		if option.Value == "true" && common.GitHubClientId == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "GitHub OAuth"})
			return
		}
	case "discord.enabled":
		if option.Value == "true" && system_setting.GetDiscordSettings().ClientId == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "Discord OAuth"})
			return
		}
	case "oidc.enabled":
		if option.Value == "true" && system_setting.GetOIDCSettings().ClientId == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "OIDC"})
			return
		}
	case "LinuxDOOAuthEnabled":
		if option.Value == "true" && common.LinuxDOClientId == "" {
			common.ApiErrorT(c, "Cannot enable {{provider}}. Enter the {{provider}} Client ID and Client Secret first.", map[string]any{"provider": "LinuxDO OAuth"})
			return
		}
	case "EmailDomainRestrictionEnabled":
		if option.Value == "true" && len(common.EmailDomainWhitelist) == 0 {
			common.ApiErrorT(c, "Cannot enable the email domain restriction. Enter the allowed email domains first.")
			return
		}
	case "WeChatAuthEnabled":
		if option.Value == "true" && common.WeChatServerAddress == "" {
			common.ApiErrorT(c, "Cannot enable WeChat login. Enter the WeChat login settings first.")
			return
		}
	case "TurnstileCheckEnabled":
		if option.Value == "true" && common.TurnstileSiteKey == "" {
			common.ApiErrorT(c, "Cannot enable Turnstile verification. Enter the Turnstile settings first.")
			return
		}
	case "TelegramOAuthEnabled":
		if option.Value == "true" && !system_setting.GetTelegramSettings().IsConfigured() {
			c.JSON(http.StatusOK, gin.H{
				"success": false,
				"code":    "TELEGRAM_OAUTH_NOT_CONFIGURED",
				"message": "Telegram OAuth is not configured or enabled. Please contact your administrator.",
			})
			return
		}
	case "theme.frontend":
		if option.Value != "default" {
			common.ApiErrorT(c, "The Classic frontend has been removed. The theme can only be set to default")
			return
		}
	case "gemini.safety_settings":
		err = model_setting.ValidateGeminiSafetySettings(option.Value.(string))
		if err != nil {
			common.ApiError(c, err)
			return
		}
	case "claude.default_max_tokens":
		err = model_setting.ValidateClaudeDefaultMaxTokens(option.Value.(string))
		if err != nil {
			common.ApiError(c, err)
			return
		}
	case "ImageRatio":
		err = ratio_setting.UpdateImageRatioByJSONString(option.Value.(string))
		if err != nil {
			common.ApiErrorT(c, "Failed to set the image ratio: {{error}}", map[string]any{"error": err.Error()})
			return
		}
	case "AudioRatio":
		err = ratio_setting.UpdateAudioRatioByJSONString(option.Value.(string))
		if err != nil {
			common.ApiErrorT(c, "Failed to set the audio ratio: {{error}}", map[string]any{"error": err.Error()})
			return
		}
	case "AudioCompletionRatio":
		err = ratio_setting.UpdateAudioCompletionRatioByJSONString(option.Value.(string))
		if err != nil {
			common.ApiErrorT(c, "Failed to set the audio completion ratio: {{error}}", map[string]any{"error": err.Error()})
			return
		}
	case "CreateCacheRatio":
		err = ratio_setting.UpdateCreateCacheRatioByJSONString(option.Value.(string))
		if err != nil {
			common.ApiErrorT(c, "Failed to set the cache creation ratio: {{error}}", map[string]any{"error": err.Error()})
			return
		}
	case "ModelRequestRateLimitGroup":
		err = setting.CheckModelRequestRateLimitGroup(option.Value.(string))
		if err != nil {
			common.ApiError(c, err)
			return
		}
	case "AutomaticDisableStatusCodes":
		_, err = operation_setting.ParseHTTPStatusCodeRanges(option.Value.(string))
		if err != nil {
			common.ApiError(c, err)
			return
		}
	case "AutomaticRetryStatusCodes":
		_, err = operation_setting.ParseHTTPStatusCodeRanges(option.Value.(string))
		if err != nil {
			common.ApiError(c, err)
			return
		}
	case "billing_setting.billing_expr":
		if !validateBillingOptionInput(c, option.Key, option.Value.(string), 0, true) {
			return
		}
	case billing_setting.PluginBillingExprOption:
		if !validateBillingOptionInput(c, option.Key, option.Value.(string), 0, true) {
			return
		}
	}
	if isPaymentComplianceOptionKey(option.Key) {
		common.ApiErrorT(c, "Compliance confirmation fields cannot be changed through the general settings API")
		return
	}
	// The request plugin API validates each instance config.
	if option.Key == request_plugin_setting.InstancesOption {
		common.ApiErrorT(c, "Request plugin instances cannot be changed through the general settings API")
		return
	}
	if option.Key == "TaskPublicAddress" && option.Value.(string) != "" {
		if err := service.ValidateTaskArtifactBaseURL(option.Value.(string)); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	if model.IsPasskeyDomainOption(option.Key) {
		change, updateErr := model.UpdatePasskeyDomainOptions(map[string]string{option.Key: option.Value.(string)}, false, "")
		if updateErr != nil {
			writePasskeyDomainSettingsError(c, updateErr)
			recordPasskeyDomainAudit(c, change, false, updateErr)
			return
		}
		recordPasskeyDomainAudit(c, change, false, nil)
		common.ApiSuccess(c, change)
		return
	}
	err = model.UpdateOption(option.Key, option.Value.(string))
	if err != nil {
		if errors.Is(err, system_setting.ErrPasskeyRPIDInvalid) {
			writeSecurityOperationError(c, err)
		} else {
			common.ApiError(c, err)
		}
		return
	}
	// 出于安全原因只记录被修改的配置项名称，不记录配置值（可能包含密钥等敏感信息）。
	recordManageAudit(c, "option.update", map[string]any{
		"key": option.Key,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
}

func validateBillingOptionInput(c *gin.Context, key, value string, tenantID int, isDefault bool) bool {
	switch key {
	case "billing_setting.billing_expr":
		expressions := make(map[string]string)
		if err := common.UnmarshalJsonStr(value, &expressions); err != nil {
			common.ApiErrorT(c, "Billing expressions must be a JSON object mapping models to expressions: {{error}}", map[string]any{"error": err.Error()})
			return false
		}
		models := make([]string, 0, len(expressions))
		for modelName := range expressions {
			models = append(models, modelName)
		}
		sort.Strings(models)
		var storedVariants map[string]string
		if isDefault || tenantID <= 0 {
			storedVariants = billing_setting.GetPluginBillingExprCopy()
		} else {
			tenantOpts, err := model.TenantOptions(tenantID)
			if err != nil {
				common.ApiError(c, err)
				return false
			}
			if raw := tenantOpts[billing_setting.PluginBillingExprOption]; raw != "" {
				_ = common.UnmarshalJsonStr(raw, &storedVariants)
			}
		}
		for _, modelName := range models {
			variants := make(map[string]any)
			for exprKey, expression := range storedVariants {
				if plugin, name, ok := billing_setting.SplitPluginBillingExprKey(exprKey); ok && name == modelName {
					variants[plugin] = expression
				}
			}
			if err := model.ValidateModelPricing(modelName, model.PricingValues{
				"billing_setting.billing_expr":          expressions[modelName],
				billing_setting.PluginBillingExprOption: variants,
			}); err != nil {
				common.ApiErrorT(c, "Invalid billing expression for model {{model}}: {{error}}", map[string]any{"model": modelName, "error": err.Error()})
				return false
			}
		}
	case billing_setting.PluginBillingExprOption:
		var expressions map[string]string
		if err := common.UnmarshalJsonStr(value, &expressions); err != nil || expressions == nil {
			common.ApiErrorMsg(c, "plugin billing expressions must be a JSON object")
			return false
		}
		for exprKey, expression := range expressions {
			plugin, name, valid := billing_setting.SplitPluginBillingExprKey(exprKey)
			if !valid {
				common.ApiErrorMsg(c, "invalid plugin billing expression key: "+exprKey)
				return false
			}
			if err := model.ValidateModelPricing(name, model.PricingValues{
				billing_setting.PluginBillingExprOption: map[string]any{plugin: expression},
			}); err != nil {
				common.ApiError(c, err)
				return false
			}
		}
	}
	return true
}
