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
import { createFileRoute, redirect } from '@tanstack/react-router'

import { SystemSettings } from '@/features/system-settings'
import { isTenantSettingsSectionPath } from '@/features/system-settings/option-scope'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

const SETTINGS_ENTRY_PATHS = new Set([
  '/system-settings',
  '/system-settings/',
  '/system-settings/site',
  '/system-settings/site/',
  '/system-settings/content',
  '/system-settings/content/',
])

export const Route = createFileRoute('/_authenticated/system-settings')({
  beforeLoad: ({ location }) => {
    const { auth } = useAuthStore.getState()

    if (auth.user?.role !== ROLE.SUPER_ADMIN) {
      throw redirect({
        to: '/403',
      })
    }
    if (
      auth.user.platform_root === false &&
      !SETTINGS_ENTRY_PATHS.has(location.pathname) &&
      !isTenantSettingsSectionPath(location.pathname)
    ) {
      throw redirect({ to: '/403' })
    }
  },
  component: SystemSettings,
})
