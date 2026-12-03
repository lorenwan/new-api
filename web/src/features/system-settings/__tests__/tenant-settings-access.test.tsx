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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from '@tanstack/react-router'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState, type ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as ContentIndexRoute } from '@/routes/_authenticated/system-settings/content/index'
import { Route as SystemSettingsRoute } from '@/routes/_authenticated/system-settings/route'
import { useAuthStore } from '@/stores/auth-store'

import { SettingsPageProvider } from '../components/settings-page-context'
import { FAQSection } from '../content/faq-section'
import { useUpdateOption } from '../hooks/use-update-option'
import { PaymentSettingsSection } from '../integrations/payment-settings-section'
import { isTenantOptionKey } from '../option-scope'
import { SiteSettings } from '../site'

type SettingsBeforeLoad = (context: { location: { pathname: string } }) => void
type SectionComponent = () => ReactNode

async function renderSettingsRoute(path: string, platformRoot: boolean) {
  useAuthStore.getState().auth.setUser({
    id: 1,
    username: 'root',
    role: ROLE.SUPER_ADMIN,
    platform_root: platformRoot,
  })
  const root = createRootRoute()
  const authenticated = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const forbidden = createRoute({
    getParentRoute: () => root,
    path: '/403',
    component: () => <span>Forbidden</span>,
  })
  const layout = createRoute({
    getParentRoute: () => authenticated,
    path: '/system-settings',
    beforeLoad: SystemSettingsRoute.options
      .beforeLoad as unknown as SettingsBeforeLoad,
    component: Outlet,
  })
  const siteSection = createRoute({
    getParentRoute: () => layout,
    path: 'site/$section',
    component: () => <span>Site section</span>,
  })
  const contentSection = createRoute({
    getParentRoute: () => layout,
    path: 'content/$section',
    component: () => <span>Content section</span>,
  })
  const billingSection = createRoute({
    getParentRoute: () => layout,
    path: 'billing/$section',
    component: () => <span>Billing section</span>,
  })
  const contentIndex = createRoute({
    getParentRoute: () => layout,
    path: 'content/',
    beforeLoad: ContentIndexRoute.options
      .beforeLoad as unknown as SettingsBeforeLoad,
  })
  const router = createRouter({
    routeTree: root.addChildren([
      forbidden,
      authenticated.addChildren([
        layout.addChildren([
          contentIndex,
          siteSection,
          contentSection,
          billingSection,
        ]),
      ]),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await act(() => router.load())
  return router
}

beforeEach(() => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => undefined)
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: [] },
  })
})

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
})

describe('system settings route access', () => {
  it.each([
    '/system-settings/site/notice',
    '/system-settings/site/header-navigation',
    '/system-settings/site/sidebar-modules',
    '/system-settings/content/announcements',
    '/system-settings/content/faq',
    '/system-settings/billing/model-pricing',
    '/system-settings/billing/group-pricing',
    '/system-settings/billing/payment',
    '/system-settings/billing/checkin',
  ])('a tenant root opens the tenant section %s', async (path) => {
    const router = await renderSettingsRoute(path, false)
    expect(router.state.location.pathname).toBe(path)
  })

  it.each([
    '/system-settings/site/system-info',
    '/system-settings/billing/currency',
  ])('a tenant root is kept out of the platform section %s', async (path) => {
    const router = await renderSettingsRoute(path, false)
    expect(router.state.location.pathname).toBe('/403')
  })

  it('a platform root opens a platform section', async () => {
    const router = await renderSettingsRoute(
      '/system-settings/site/system-info',
      true
    )
    expect(router.state.location.pathname).toBe(
      '/system-settings/site/system-info'
    )
  })

  it('the console content entry opens announcements for a tenant root', async () => {
    const router = await renderSettingsRoute('/system-settings/content', false)
    expect(router.state.location.pathname).toBe(
      '/system-settings/content/announcements'
    )
  })
})

function SectionFixture() {
  const [container, setContainer] = useState<HTMLDivElement | null>(null)
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  )
  return (
    <QueryClientProvider client={client}>
      <div ref={setContainer} />
      <SettingsPageProvider actionsContainer={container}>
        <Outlet />
      </SettingsPageProvider>
    </QueryClientProvider>
  )
}

function PlatformOptionSaver() {
  const updateOption = useUpdateOption()
  return (
    <button
      type='button'
      onClick={() =>
        updateOption.mutate({ key: 'RegisterEnabled', value: true })
      }
    >
      Save platform option
    </button>
  )
}

async function renderSection(
  path: string,
  component: SectionComponent = () => null
) {
  const root = createRootRoute()
  const authenticated = createRoute({
    getParentRoute: () => root,
    id: '_authenticated',
  })
  const layout = createRoute({
    getParentRoute: () => authenticated,
    path: '/system-settings',
    component: SectionFixture,
  })
  const section = createRoute({
    getParentRoute: () => layout,
    path: 'content/$section',
    component,
  })
  const siteSection = createRoute({
    getParentRoute: () => layout,
    path: 'site/$section',
    component,
  })
  const router = createRouter({
    routeTree: root.addChildren([
      authenticated.addChildren([layout.addChildren([section, siteSection])]),
    ]),
    history: createMemoryHistory({ initialEntries: [path] }),
  })
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await act(() => router.load())
  return router
}

describe('tenant settings read and write scope', () => {
  it('a tenant section saves through the explicit tenant scope', async () => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    await renderSection('/system-settings/content/faq?tenant=a', () => (
      <FAQSection enabled={false} data='[]' />
    ))
    await userEvent.click(await screen.findByRole('switch'))
    await waitFor(() =>
      expect(put).toHaveBeenCalledExactlyOnceWith(
        '/api/option/',
        { key: 'console_setting.faq_enabled', value: true },
        { params: { tenant: 'a' } }
      )
    )
  })

  it('a platform option save never carries the tenant scope', async () => {
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    await renderSection('/system-settings/content/faq?tenant=a', () => (
      <PlatformOptionSaver />
    ))
    await userEvent.click(
      await screen.findByRole('button', { name: 'Save platform option' })
    )
    await waitFor(() =>
      expect(put).toHaveBeenCalledExactlyOnceWith('/api/option/', {
        key: 'RegisterEnabled',
        value: true,
      })
    )
  })

  it('a tenant settings page reads the target tenant options', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: [] },
    })
    await renderSection(
      '/system-settings/site/header-navigation?tenant=a',
      () => <SiteSettings />
    )
    await waitFor(() =>
      expect(get).toHaveBeenCalledWith('/api/option/', {
        params: { tenant: 'a' },
      })
    )
  })
})

function PaymentSectionFixture() {
  const [actions, setActions] = useState<HTMLDivElement | null>(null)
  return (
    <SettingsPageProvider actionsContainer={actions}>
      <div ref={setActions} />
      <PaymentSettingsSection
        defaultValues={{
          PayAddress: '',
          EpayId: '',
          EpayKey: '',
          EpaySignType: 'MD5',
          EpayMerchantPrivateKey: '',
          EpayPlatformPublicKey: '',
          Price: 7.3,
          MinTopUp: 1,
          CustomCallbackAddress: '',
          PayMethods: '[]',
          AmountOptions: '[]',
          AmountDiscount: '{}',
          StripeApiSecret: '',
          StripeWebhookSecret: '',
          StripePriceId: '',
          StripeUnitPrice: 8,
          StripeMinTopUp: 1,
          StripePromotionCodesEnabled: false,
          CreemApiKey: '',
          CreemWebhookSecret: '',
          CreemTestMode: false,
          CreemProducts: '[]',
        }}
        waffoDefaultValues={{
          WaffoEnabled: false,
          WaffoApiKey: '',
          WaffoPrivateKey: '',
          WaffoPublicCert: '',
          WaffoSandboxPublicCert: '',
          WaffoSandboxApiKey: '',
          WaffoSandboxPrivateKey: '',
          WaffoSandbox: false,
          WaffoMerchantId: '',
          WaffoCurrency: 'USD',
          WaffoUnitPrice: 1,
          WaffoMinTopUp: 1,
          WaffoNotifyUrl: '',
          WaffoReturnUrl: '',
          WaffoPayMethods: '[]',
        }}
        waffoPancakeDefaultValues={{
          WaffoPancakeMerchantID: '',
          WaffoPancakePrivateKey: '',
          WaffoPancakeReturnURL: '',
        }}
        waffoPancakeWebhookTestURL='https://example.com/api/payment/callback/alpha/waffo_pancake_webhook_test'
        waffoPancakeWebhookProdURL='https://example.com/api/payment/callback/alpha/waffo_pancake_webhook_prod'
        complianceDefaults={{
          confirmed: true,
          termsVersion: 'v1',
          confirmedAt: 1,
          confirmedBy: 1,
        }}
      />
    </SettingsPageProvider>
  )
}

describe('tenant payment settings tabs and option scope', () => {
  it('classifies payment gateway options as tenant-scoped', () => {
    for (const key of [
      'StripeApiSecret',
      'StripeWebhookSecret',
      'StripePriceId',
      'StripeUnitPrice',
      'StripeMinTopUp',
      'StripePromotionCodesEnabled',
      'CreemApiKey',
      'CreemProducts',
      'CreemTestMode',
      'CreemWebhookSecret',
    ]) {
      expect(isTenantOptionKey(key)).toBe(true)
    }
    expect(isTenantOptionKey('WaffoApiKey')).toBe(true)
    expect(isTenantOptionKey('WaffoEnabled')).toBe(true)
  })

  it('exposes all payment gateway tabs to tenant root', async () => {
    useAuthStore.getState().auth.setUser({
      id: 2,
      username: 'tenant-root',
      role: ROLE.SUPER_ADMIN,
      platform_root: false,
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <PaymentSectionFixture />
      </QueryClientProvider>
    )
    expect(screen.getByRole('tab', { name: 'General' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Epay' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Stripe' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Creem' })).toBeInTheDocument()
    expect(
      screen.getByRole('tab', { name: 'Waffo Pancake' })
    ).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Waffo' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('tab', { name: 'Waffo Pancake' }))
    expect(
      screen.getByText(
        'https://example.com/api/payment/callback/alpha/waffo_pancake_webhook_prod'
      )
    ).toBeInTheDocument()
    expect(
      screen.queryByText('<ServerAddress>/api/waffo-pancake/webhook/prod')
    ).not.toBeInTheDocument()
  })

  it('exposes all six payment tabs to platform root', () => {
    useAuthStore.getState().auth.setUser({
      id: 1,
      username: 'platform-root',
      role: ROLE.SUPER_ADMIN,
      platform_root: true,
    })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <PaymentSectionFixture />
      </QueryClientProvider>
    )
    expect(screen.getByRole('tab', { name: 'Stripe' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Creem' })).toBeInTheDocument()
    expect(
      screen.getByRole('tab', { name: 'Waffo Pancake' })
    ).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Waffo' })).toBeInTheDocument()
  })
})
