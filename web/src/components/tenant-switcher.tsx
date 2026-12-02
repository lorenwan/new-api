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
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'

type TenantSwitcherProps = {
  current?: string
  tenants: { slug: string; name: string }[]
  onManage?: () => void
  onSelect: (slug: string) => void
}

export function TenantSwitcher(props: TenantSwitcherProps) {
  const { t } = useTranslation()
  const current = props.tenants.find((tenant) => tenant.slug === props.current)
  if (!current && !props.tenants.length && !props.onManage) return null

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        aria-label={t('Current tenant')}
        render={
          <Button variant='ghost' className='max-w-28 truncate sm:max-w-44' />
        }
      >
        {current?.name ?? t('Current tenant')}
      </DropdownMenuTrigger>
      <DropdownMenuContent align='end'>
        {props.tenants.map((tenant) => (
          <DropdownMenuItem
            key={tenant.slug}
            onClick={() => props.onSelect(tenant.slug)}
          >
            {tenant.name}
          </DropdownMenuItem>
        ))}
        {props.onManage && (
          <DropdownMenuItem onClick={props.onManage}>
            {t('Manage tenants')}
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
