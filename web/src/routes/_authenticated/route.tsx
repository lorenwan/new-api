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
import {
  createFileRoute,
  redirect,
  type ErrorComponentProps,
} from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import { AuthenticatedLayout } from '@/components/layout'
import { TenantSwitcher } from '@/components/tenant-switcher'
import { GeneralError } from '@/features/errors/general-error'
import { resolveAuthentication } from '@/lib/auth-session'
import { getStatusQueryOptions } from '@/lib/status-query'
import { getTenantSelf, getTenants, type Tenant } from '@/lib/tenant'
import { useAuthStore } from '@/stores/auth-store'

class TenantSelectionError extends Error {
  constructor(
    readonly tenants: Tenant[],
    readonly platformRoot: boolean
  ) {
    super('Tenant access denied')
  }
}

function switchTenant(slug: string) {
  const target = new URL(window.location.href)
  if (target.pathname.replace(/\/$/, '') === '/users/tenants') {
    target.pathname = '/dashboard'
  }
  target.searchParams.delete('scope')
  target.searchParams.set('tenant', slug)
  window.location.assign(target)
}

function manageTenants() {
  window.location.assign('/users/tenants')
}

function TenantLayout() {
  const { selectedTenant, tenants, platformRoot } = Route.useRouteContext()
  return (
    <AuthenticatedLayout
      tenantSwitcher={
        <TenantSwitcher
          current={selectedTenant}
          tenants={tenants}
          onSelect={switchTenant}
          onManage={platformRoot ? manageTenants : undefined}
        />
      }
    />
  )
}

function TenantRouteError({ error }: ErrorComponentProps) {
  const { t } = useTranslation()
  if (!(error instanceof TenantSelectionError)) {
    return <GeneralError error={error} />
  }

  return (
    <main className='mx-auto flex max-w-lg flex-col items-start gap-4 p-8'>
      <h1 className='text-2xl font-semibold'>
        {error.tenants.length
          ? t('Tenant access denied')
          : t('You have not joined any tenants')}
      </h1>
      <TenantSwitcher
        tenants={error.tenants}
        onSelect={switchTenant}
        onManage={error.platformRoot ? manageTenants : undefined}
      />
    </main>
  )
}

export const Route = createFileRoute('/_authenticated')({
  beforeLoad: async ({ context, location, cause }) => {
    // The root guard may have skipped its refresh because no session hint was
    // present. That skip is an optimization for public pages and must not
    // decide a protected route, so resolve against the server before
    // redirecting. An in-memory session returns without a request.
    await resolveAuthentication()

    const { auth } = useAuthStore.getState()

    if (!auth.user || !auth.accessToken) {
      throw redirect({
        to: '/sign-in',
        search: { redirect: location.href },
      })
    }

    const tenants = await getTenants()
    const platformRoot = auth.user.platform_root === true
    const target = new URL(location.href, window.location.origin)
    if (
      target.pathname.replace(/\/$/, '') === '/users/tenants' &&
      platformRoot
    ) {
      return { tenants, platformRoot, selectedTenant: undefined }
    }
    if (
      target.pathname.replace(/\/$/, '') === '/users' &&
      target.searchParams.get('scope') === 'platform'
    ) {
      if (!platformRoot || target.searchParams.has('tenant')) {
        throw new TenantSelectionError(tenants, platformRoot)
      }
      return { tenants, platformRoot, selectedTenant: undefined }
    }
    const explicit = target.searchParams.get('tenant')
    const last = localStorage.getItem(`last-tenant:${auth.user.id}`)
    const selected =
      explicit !== null
        ? tenants.find((tenant) => tenant.slug === explicit)
        : (tenants.find((tenant) => tenant.slug === last) ??
          tenants.find((tenant) => tenant.is_default) ??
          tenants[0])
    if (!selected) throw new TenantSelectionError(tenants, platformRoot)
    if (explicit === null) {
      target.searchParams.set('tenant', selected.slug)
      throw redirect({
        href: target.pathname + target.search + target.hash,
        replace: true,
      })
    }
    const self = await getTenantSelf(selected.slug)
    if (cause !== 'preload') {
      auth.setUser(self)
      localStorage.setItem(`last-tenant:${auth.user.id}`, selected.slug)
    }
    await context.queryClient
      .ensureQueryData(getStatusQueryOptions(selected.slug))
      .catch(() => null)
    return { tenants, platformRoot, selectedTenant: selected.slug }
  },
  component: TenantLayout,
  errorComponent: TenantRouteError,
})
