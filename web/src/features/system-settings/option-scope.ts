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
 * Option keys the backend stores and applies per tenant: pricing, merchants
 * and rewards, group routing, business notices and console content, and
 * module visibility. Mirrors `model.IsTenantOptionKey`; everything else is a
 * platform setting managed through the platform scope.
 */
const TENANT_OPTION_KEYS = new Set([
  // Pricing
  'ModelPrice',
  'ModelRatio',
  'CompletionRatio',
  'CacheRatio',
  'CreateCacheRatio',
  'ImageRatio',
  'AudioRatio',
  'AudioCompletionRatio',
  'ExposeRatioEnabled',
  'billing_setting.billing_mode',
  'billing_setting.billing_expr',
  'billing_setting.plugin_billing_expr',
  'tool_price_setting.prices',
  // Merchants, top-up and rewards
  'PayAddress',
  'CustomCallbackAddress',
  'EpayId',
  'EpayKey',
  'Price',
  'USDExchangeRate',
  'MinTopUp',
  'TopUpLink',
  'TopupGroupRatio',
  'PayMethods',
  'StripeMinTopUp',
  'StripeApiSecret',
  'StripeWebhookSecret',
  'StripePriceId',
  'StripeUnitPrice',
  'StripePromotionCodesEnabled',
  'CreemApiKey',
  'CreemProducts',
  'CreemTestMode',
  'CreemWebhookSecret',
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
  'WaffoSubscriptionReturnUrl',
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
  'QuotaForNewUser',
  'QuotaForInviter',
  'QuotaForInvitee',
  // Group routing
  'GroupRatio',
  'GroupGroupRatio',
  'UserUsableGroups',
  'AutoGroups',
  'DefaultUseAutoGroup',
  'MaxTokenAutoGroups',
  'group_ratio_setting.group_special_usable_group',
  // Business notices and console content
  'Notice',
  'Chats',
  'console_setting.api_info',
  'console_setting.api_info_enabled',
  'console_setting.uptime_kuma_groups',
  'console_setting.uptime_kuma_enabled',
  'console_setting.announcements',
  'console_setting.announcements_enabled',
  'console_setting.faq',
  'console_setting.faq_enabled',
  // Module visibility
  'HeaderNavModules',
  'SidebarModulesAdmin',
])

const TENANT_OPTION_KEY_PREFIXES = [
  'payment_setting.',
  'quota_setting.',
  'task_pricing_setting.',
]

export function isTenantOptionKey(key: string): boolean {
  if (TENANT_OPTION_KEYS.has(key)) return true
  if (key.startsWith('payment_setting.compliance_')) return false
  return TENANT_OPTION_KEY_PREFIXES.some((prefix) => key.startsWith(prefix))
}

/**
 * Settings sections a tenant Root may open: the classified tenant settings
 * whose console pages work through the general options API. Everything else
 * in system settings stays platform-only.
 */
export const TENANT_SETTINGS_SECTION_PATHS = new Set([
  '/system-settings/site/notice',
  '/system-settings/site/header-navigation',
  '/system-settings/site/sidebar-modules',
  '/system-settings/content/announcements',
  '/system-settings/content/api-info',
  '/system-settings/content/faq',
  '/system-settings/content/uptime-kuma',
  '/system-settings/content/chat',
])

export function isTenantSettingsSectionPath(path: string): boolean {
  return TENANT_SETTINGS_SECTION_PATHS.has(path.replace(/\/$/, ''))
}
