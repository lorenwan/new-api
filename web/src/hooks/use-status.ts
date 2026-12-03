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
import { useQuery } from '@tanstack/react-query'

import type { SystemStatus } from '@/features/auth/types'
import { getStatusQueryOptions, readCachedStatus } from '@/lib/status-query'
import { getCurrentTenantKey } from '@/lib/tenant'

/** Seed value from the persisted snapshot, so the first render is not empty. */
function getInitialStatus(tenantKey: string): SystemStatus | undefined {
  return (readCachedStatus(tenantKey) as SystemStatus | null) ?? undefined
}

/**
 * Subscribe to the shared `/api/status` query for the active tenant.
 */
export function useStatus() {
  const tenantKey = getCurrentTenantKey()
  const { data, isLoading, error } = useQuery({
    ...getStatusQueryOptions(tenantKey),
    // Use localStorage data as initial data
    placeholderData: getInitialStatus(tenantKey),
  })

  return {
    status: (data as SystemStatus | null) ?? null,
    loading: isLoading,
    error,
  }
}
