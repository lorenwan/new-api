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
import { QueryClient } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { api } from '@/lib/http-client'
import {
  getModuleAccessForGuard,
  isSidebarModuleEnabled,
} from '@/lib/nav-modules'
import {
  clearCachedStatus,
  getStatusQueryKey,
  getStatusStorageKey,
  readCachedStatus,
} from '@/lib/status-query'

describe('tenant-scoped status and module visibility', () => {
  beforeEach(() => {
    window.localStorage.clear()
    window.history.replaceState({}, '', '/')
  })

  afterEach(() => {
    vi.restoreAllMocks()
    window.localStorage.clear()
    window.history.replaceState({}, '', '/')
  })

  it('uses distinct status query keys and storage keys per tenant', () => {
    expect(getStatusQueryKey('default')).toEqual(['status', 'default'])
    expect(getStatusQueryKey('alpha')).toEqual(['status', 'alpha'])
    expect(getStatusStorageKey('default')).toBe('status')
    expect(getStatusStorageKey('alpha')).toBe('status:alpha')
  })

  it('requests /api/status with target tenant and isolates cached snapshots', async () => {
    const getSpy = vi.spyOn(api, 'get').mockImplementation(async (_url, cfg) => {
      const tenant = (cfg?.params as Record<string, string> | undefined)?.tenant
      if (tenant === 'alpha') {
        return {
          data: {
            success: true,
            data: {
              HeaderNavModules: JSON.stringify({
                pricing: { enabled: false, requireAuth: false },
                rankings: { enabled: true, requireAuth: true },
              }),
              SidebarModulesAdmin: JSON.stringify({
                chat: { playground: false },
              }),
            },
          },
        }
      }
      return {
        data: {
          success: true,
          data: {
            HeaderNavModules: JSON.stringify({
              pricing: { enabled: true, requireAuth: false },
              rankings: { enabled: true, requireAuth: false },
            }),
            SidebarModulesAdmin: JSON.stringify({
              chat: { playground: true },
            }),
          },
        },
      }
    })

    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })

    const alphaPricing = await getModuleAccessForGuard(
      queryClient,
      'pricing',
      'alpha'
    )
    const alphaRankings = await getModuleAccessForGuard(
      queryClient,
      'rankings',
      'alpha'
    )
    const defaultPricing = await getModuleAccessForGuard(
      queryClient,
      'pricing',
      'default'
    )

    expect(alphaPricing).toEqual({ enabled: false, requireAuth: false })
    expect(alphaRankings).toEqual({ enabled: true, requireAuth: true })
    expect(defaultPricing).toEqual({ enabled: true, requireAuth: false })

    expect(isSidebarModuleEnabled('chat', 'playground', 'alpha')).toBe(false)
    expect(isSidebarModuleEnabled('chat', 'playground', 'default')).toBe(true)

    expect(readCachedStatus('alpha')).not.toBeNull()
    expect(readCachedStatus('default')).not.toBeNull()
    clearCachedStatus('alpha')
    expect(readCachedStatus('alpha')).toBeNull()
    expect(readCachedStatus('default')).not.toBeNull()

    expect(getSpy).toHaveBeenCalledWith('/api/status', {
      params: { tenant: 'alpha' },
    })
    expect(getSpy).toHaveBeenCalledWith('/api/status')
  })
})
