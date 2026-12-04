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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { EmptyState } from '@/components/empty-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { handleServerError } from '@/lib/handle-server-error'
import { api } from '@/lib/http-client'
import { requireServerSuccess } from '@/lib/server-error-message'
import type { Tenant } from '@/lib/tenant'

type Result<T> = { success: boolean; data: T; message?: string }

export type DeploymentReconciliationRecord = {
  id: number
  tenant_id: number
  user_id: number
  provider: string
  resource_name: string
  external_deployment_id: string
  status: string
  error_message: string
  created_at: number
  updated_at: number
}

type AutoReconcileResponse = {
  reconciled_count: number
  reconciled_ids: number[]
  skipped: Array<{
    reconcile_id: number
    reason: string
  }>
}

interface DeploymentReconciliationSectionProps {
  tenants: Tenant[]
}

const STATUS_OPTIONS = [
  'all',
  'bind_failed',
  'pending',
  'external_failed',
  'bound',
  'reconciled',
  'dismissed',
] as const

export function DeploymentReconciliationSection(
  props: DeploymentReconciliationSectionProps
) {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [statusFilter, setStatusFilter] = useState<string>('bind_failed')
  const [page, setPage] = useState(1)
  const [reconcileId, setReconcileId] = useState('')
  const [targetTenantId, setTargetTenantId] = useState('')
  const [externalId, setExternalId] = useState('')
  const [resourceName, setResourceName] = useState('')

  function getStatusLabel(status: string) {
    switch (status) {
      case 'all':
        return t('All')
      case 'bind_failed':
        return t('Bind Failed')
      case 'pending':
        return t('Pending')
      case 'external_failed':
        return t('External Failed')
      case 'bound':
        return t('Bound')
      case 'reconciled':
        return t('Reconciled')
      case 'dismissed':
        return t('Dismissed')
      default:
        return status
    }
  }

  const reconciliations = useQuery({
    queryKey: ['platform', 'deployment-reconciliations', statusFilter, page],
    queryFn: async () => {
      const { data } = await api.get<
        Result<{
          items: DeploymentReconciliationRecord[]
          total: number
          page: number
          page_size: number
        }>
      >('/api/tenants/deployments/reconciliations', {
        params: {
          p: page,
          page_size: 10,
          status: statusFilter === 'all' ? undefined : statusFilter,
        },
      })
      return requireServerSuccess(data).data
    },
  })

  async function refreshReconciliations() {
    await queryClient.invalidateQueries({
      queryKey: ['platform', 'deployment-reconciliations'],
    })
  }

  const bindMutation = useMutation({
    mutationFn: async (payload: {
      reconcile_id: number
      tenant_id: number
      external_deployment_id: string
      resource_name: string
    }) => {
      const { data } = await api.post<Result<unknown>>(
        '/api/tenants/deployments/reconcile',
        payload
      )
      return requireServerSuccess(data)
    },
    onSuccess: async () => {
      toast.success(t('Deployment ownership reconciled successfully'))
      setReconcileId('')
      setExternalId('')
      setResourceName('')
      await refreshReconciliations()
    },
    onError: (error) => handleServerError(error),
  })

  const autoReconcileMutation = useMutation({
    mutationFn: async () => {
      const { data } = await api.post<Result<AutoReconcileResponse>>(
        '/api/tenants/deployments/reconcile/auto',
        {}
      )
      return requireServerSuccess(data).data
    },
    onSuccess: async (result) => {
      toast.success(
        t('Auto reconcile completed: {{count}} bound', {
          count: result.reconciled_count,
        })
      )
      await refreshReconciliations()
    },
    onError: (error) => handleServerError(error),
  })

  const dismissMutation = useMutation({
    mutationFn: async (id: number) => {
      const { data } = await api.post<Result<unknown>>(
        '/api/tenants/deployments/reconcile',
        {
          reconcile_id: id,
          action: 'dismiss',
        }
      )
      return requireServerSuccess(data)
    },
    onSuccess: async () => {
      toast.success(t('Saved successfully'))
      await refreshReconciliations()
    },
    onError: (error) => handleServerError(error),
  })

  const submitting =
    bindMutation.isPending ||
    autoReconcileMutation.isPending ||
    dismissMutation.isPending

  function handleBindSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const parsedReconcileId = reconcileId.trim() ? Number(reconcileId.trim()) : 0
    const parsedTenantId = targetTenantId.trim()
      ? Number(targetTenantId.trim())
      : 0
    bindMutation.mutate({
      reconcile_id: parsedReconcileId,
      tenant_id: parsedTenantId,
      external_deployment_id: externalId.trim(),
      resource_name: resourceName.trim(),
    })
  }

  function handleAutoReconcile() {
    autoReconcileMutation.mutate()
  }

  function handleDismiss(id: number) {
    dismissMutation.mutate(id)
  }

  function selectRecordForReconcile(record: DeploymentReconciliationRecord) {
    setReconcileId(String(record.id))
    setTargetTenantId(String(record.tenant_id))
    setExternalId(record.external_deployment_id || '')
    setResourceName(record.resource_name || '')
  }

  const items = reconciliations.data?.items ?? []
  const total = reconciliations.data?.total ?? 0
  const pageSize = reconciliations.data?.page_size ?? 10

  const selectedTenant = props.tenants.find(
    (tenant) => String(tenant.id) === targetTenantId
  )

  return (
    <Card>
      <CardHeader className='flex flex-row flex-wrap items-start justify-between gap-4'>
        <div className='space-y-1'>
          <CardTitle className='text-base'>
            {t('External deployment reconciliation')}
          </CardTitle>
          <CardDescription>
            {t(
              'Bind existing external deployment IDs to tenants or reconcile failed local bindings.'
            )}
          </CardDescription>
        </div>
        <Button
          type='button'
          variant='outline'
          disabled={submitting}
          onClick={() => void handleAutoReconcile()}
        >
          {t('Auto reconcile')}
        </Button>
      </CardHeader>

      <CardContent className='space-y-6'>
        <form
          className='grid gap-4 sm:grid-cols-2'
          onSubmit={(event) => void handleBindSubmit(event)}
        >
          <div className='space-y-1.5'>
            <Label htmlFor='reconcile-tenant-id'>{t('Tenant')}</Label>
            <Select
              value={targetTenantId}
              onValueChange={(value) => {
                if (value !== null) setTargetTenantId(value)
              }}
            >
              <SelectTrigger id='reconcile-tenant-id' className='w-full'>
                <SelectValue placeholder={t('Select tenant')}>
                  {selectedTenant
                    ? `${selectedTenant.name} (${selectedTenant.slug})`
                    : t('Select tenant')}
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                {props.tenants.map((tenant) => (
                  <SelectItem key={tenant.id} value={String(tenant.id)}>
                    {tenant.name} ({tenant.slug})
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='reconcile-external-id'>
              {t('External deployment ID')}
            </Label>
            <Input
              id='reconcile-external-id'
              value={externalId}
              onChange={(event) => setExternalId(event.target.value)}
              placeholder='dep-...'
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='reconcile-resource-name'>
              {t('Resource name')}
            </Label>
            <Input
              id='reconcile-resource-name'
              value={resourceName}
              onChange={(event) => setResourceName(event.target.value)}
            />
          </div>
          <div className='space-y-1.5'>
            <Label htmlFor='reconcile-record-id'>
              {t('Reconciliation ID (optional)')}
            </Label>
            <Input
              id='reconcile-record-id'
              type='number'
              min='1'
              value={reconcileId}
              onChange={(event) => setReconcileId(event.target.value)}
            />
          </div>
          <div className='sm:col-span-2'>
            <Button type='submit' disabled={submitting}>
              {t('Bind deployment to tenant')}
            </Button>
          </div>
        </form>

        <div className='space-y-3 border-t pt-4'>
          <div className='flex items-center gap-3'>
            <Label htmlFor='reconcile-status-filter'>{t('Status')}</Label>
            <Select
              value={statusFilter}
              onValueChange={(value) => {
                if (value !== null) {
                  setStatusFilter(value)
                  setPage(1)
                }
              }}
            >
              <SelectTrigger id='reconcile-status-filter' className='w-48'>
                <SelectValue>{getStatusLabel(statusFilter)}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {STATUS_OPTIONS.map((status) => (
                  <SelectItem key={status} value={status}>
                    {getStatusLabel(status)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

        <div className='space-y-2'>
          {items.map((record) => (
            <div
              key={record.id}
              className='flex flex-wrap items-center justify-between gap-2 rounded-md border p-3 text-sm'
            >
              <div className='space-y-1'>
                <div className='flex flex-wrap items-center gap-2'>
                  <span className='font-medium'>#{record.id}</span>
                  <Badge variant='outline'>
                    {getStatusLabel(record.status)}
                  </Badge>
                  <span>
                    {t('Tenant ID')}: {record.tenant_id}
                  </span>
                  {record.external_deployment_id && (
                    <span className='font-mono text-xs'>
                      {record.external_deployment_id}
                    </span>
                  )}
                  {record.resource_name && <span>{record.resource_name}</span>}
                </div>
                {record.error_message && (
                  <p className='text-destructive text-xs'>
                    {record.error_message}
                  </p>
                )}
              </div>
              <div className='flex gap-2'>
                <Button
                  type='button'
                  size='sm'
                  variant='outline'
                  disabled={submitting}
                  onClick={() => selectRecordForReconcile(record)}
                >
                  {t('Select')}
                </Button>
                {(record.status === 'bind_failed' ||
                  record.status === 'pending') && (
                  <Button
                    type='button'
                    size='sm'
                    variant='ghost'
                    disabled={submitting}
                    onClick={() => void handleDismiss(record.id)}
                  >
                    {t('Dismiss')}
                  </Button>
                )}
              </div>
            </div>
          ))}
          {items.length === 0 && (
            <EmptyState
              title={t('No reconciliation records found.')}
              className='min-h-[160px]'
            />
          )}
        </div>

        {total > pageSize && (
          <div className='flex items-center gap-2'>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={page <= 1}
              onClick={() => setPage((p) => Math.max(1, p - 1))}
            >
              {t('Previous')}
            </Button>
            <Button
              type='button'
              size='sm'
              variant='outline'
              disabled={page * pageSize >= total}
              onClick={() => setPage((p) => p + 1)}
            >
              {t('Next')}
            </Button>
          </div>
        )}
        </div>
      </CardContent>
    </Card>
  )
}
