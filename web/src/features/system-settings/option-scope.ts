/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

/**
 * Option keys the backend stores and applies per tenant: business notices and
 * chat presets, console content, and module visibility. Mirrors
 * `model.IsTenantOptionKey`; everything else is a platform setting managed
 * through the platform scope. Pricing, merchant, reward and group-routing
 * keys stay platform-scoped until their consumers read per-tenant values.
 */
const TENANT_OPTION_KEYS = new Set([
  // Business notices and console content
  'Notice',
  'Chats',
  'console_setting.api_info',
  'console_setting.api_info_enabled',
  'console_setting.uptime_kuma_enabled',
  'console_setting.announcements',
  'console_setting.announcements_enabled',
  'console_setting.faq',
  'console_setting.faq_enabled',
  // Check-in rewards
  'checkin_setting.enabled',
  'checkin_setting.min_quota',
  'checkin_setting.max_quota',
  // Group routing and pricing
  'GroupRatio',
  'GroupGroupRatio',
  'UserUsableGroups',
  'AutoGroups',
  'MaxTokenAutoGroups',
  'DefaultUseAutoGroup',
  'group_ratio_setting.group_special_usable_group',
  'ModelPrice',
  'ModelRatio',
  'CompletionRatio',
  'CacheRatio',
  'CreateCacheRatio',
  'ImageRatio',
  'AudioRatio',
  'AudioCompletionRatio',
  'billing_setting.billing_expr',
  'billing_setting.billing_mode',
  'billing_setting.plugin_billing_expr',
  // Payment merchants & EPay top-up
  'PayAddress',
  'EpayId',
  'EpayKey',
  'CustomCallbackAddress',
  'Price',
  'MinTopUp',
  'PayMethods',
  'TopUpLink',
  'TopupGroupRatio',
  'payment_setting.epay_sign_type',
  'payment_setting.epay_merchant_private_key',
  'payment_setting.epay_platform_public_key',
  'payment_setting.amount_options',
  'payment_setting.amount_discount',
  // Stripe top-up
  'StripeApiSecret',
  'StripeWebhookSecret',
  'StripePriceId',
  'StripeUnitPrice',
  'StripeMinTopUp',
  'StripePromotionCodesEnabled',
  // Creem top-up
  'CreemApiKey',
  'CreemProducts',
  'CreemTestMode',
  'CreemWebhookSecret',
  // Waffo payment gateways
  'WaffoEnabled',
  'WaffoApiKey',
  'WaffoPrivateKey',
  'WaffoPublicCert',
  'WaffoSandboxPublicCert',
  'WaffoSandboxApiKey',
  'WaffoSandboxPrivateKey',
  'WaffoSandbox',
  'WaffoMerchantId',
  'WaffoNotifyUrl',
  'WaffoReturnUrl',
  'WaffoCurrency',
  'WaffoUnitPrice',
  'WaffoMinTopUp',
  'WaffoPayMethods',
  'WaffoPancakeMerchantID',
  'WaffoPancakePrivateKey',
  'WaffoPancakeReturnURL',
  'WaffoPancakeUnitPrice',
  'WaffoPancakeMinTopUp',
  'WaffoPancakeStoreID',
  'WaffoPancakeProductID',
  // Module visibility
  'HeaderNavModules',
  'SidebarModulesAdmin',
])

export function isTenantOptionKey(key: string): boolean {
  return TENANT_OPTION_KEYS.has(key)
}

/**
 * Settings sections a tenant Root may open: the classified tenant settings
 * whose console pages work through the general options API and whose content
 * is served per tenant. Everything else in system settings stays
 * platform-only.
 */
export const TENANT_SETTINGS_SECTION_PATHS = new Set([
  '/system-settings/site/notice',
  '/system-settings/site/header-navigation',
  '/system-settings/site/sidebar-modules',
  '/system-settings/content/announcements',
  '/system-settings/content/api-info',
  '/system-settings/content/faq',
  '/system-settings/content/chat',
  '/system-settings/billing/model-pricing',
  '/system-settings/billing/group-pricing',
  '/system-settings/billing/payment',
  '/system-settings/billing/checkin',
])

export function isTenantSettingsSectionPath(path: string): boolean {
  return TENANT_SETTINGS_SECTION_PATHS.has(path.replace(/\/$/, ''))
}
