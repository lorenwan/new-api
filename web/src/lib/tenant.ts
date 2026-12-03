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
import { api } from '@/lib/http-client'
import { requireServerSuccess } from '@/lib/server-error-message'
import type { AuthUser } from '@/stores/auth-store'

export type Tenant = {
  id: number
  slug: string
  name: string
  is_default: boolean
  role: number
  status: number
}

type Response<T> = { success: boolean; data: T; message?: string }

export function getCurrentTenantKey(): string {
  if (typeof window === 'undefined') return 'default'
  return new URLSearchParams(window.location.search).get('tenant') || 'default'
}

export async function getTenants(): Promise<Tenant[]> {
  const response = await api.get<Response<Tenant[]>>('/api/user/self/tenants')
  return requireServerSuccess(response.data).data
}

export async function getTenantSelf(slug: string): Promise<AuthUser> {
  const response = await api.get<Response<AuthUser>>('/api/user/self', {
    params: { tenant: slug },
  })
  return requireServerSuccess(response.data).data
}
