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
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useMemo, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { CopyButton } from '@/components/copy-button'
import { EmptyState } from '@/components/empty-state'
import { SectionPageLayout } from '@/components/layout'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import {
  ComboboxInput,
  type ComboboxInputOption,
} from '@/components/ui/combobox-input'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
import { formatQuota } from '@/lib/format'
import { api } from '@/lib/http-client'
import { getRoleLabelKey, ROLE } from '@/lib/roles'
import {
  getServerErrorMessage,
  requireServerSuccess,
} from '@/lib/server-error-message'
import type { Tenant } from '@/lib/tenant'

import { DeploymentReconciliationSection } from './components/deployment-reconciliation-section'

type Result<T> = { success: boolean; data: T; message?: string }

type Membership = {
  tenant_id: number
  role: number
  group: string
  membership_status: number
}

type PlatformUserSummary = {
  id: number
  username: string
  display_name?: string
  email?: string
  role?: number
  group?: string
  quota?: number
  status?: number
}

type TenantSummary = {
  member_count: number
  active_member_count: number
  channel_count: number
  enabled_channel_count: number
  active_token_count: number
  total_quota: number
  total_used_quota: number
  notice: string
}

export function TenantManagement() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [page, setPage] = useState(1)
  const [searchTerm, setSearchTerm] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | '1' | '2'>('all')
  const [selected, setSelected] = useState<Tenant>()
  const [tenantDialog, setTenantDialog] = useState<'create' | 'edit' | null>(
    null
  )
  const [memberSheet, setMemberSheet] = useState<'assign' | 'edit' | null>(null)
  const [editingMember, setEditingMember] = useState<PlatformUserSummary>()
  const [userID, setUserID] = useState('')
  const [memberships, setMemberships] = useState<{
    userID: string
    entries: Membership[]
  }>()
  const [saving, setSaving] = useState(false)
  const [removeOpen, setRemoveOpen] = useState(false)
  const verification = useSecureVerification()
  const tenants = useQuery({
    queryKey: ['platform', 'tenants', page],
    queryFn: async () => {
      const { data } = await api.get<
        Result<{ items: Tenant[]; total: number; page_size: number }>
      >('/api/tenants', {
        params: { p: page },
      })
      return requireServerSuccess(data).data
    },
  })

  const activeTenant = selected ?? tenants.data?.items[0]

  const deploymentSettings = useQuery({
    queryKey: ['platform', 'deployment-settings'],
    retry: false,
    queryFn: async () => {
      try {
        const { data } = await api.get<Result<{ enabled?: boolean }>>(
          '/api/deployments/settings'
        )
        return Boolean(data?.success && data?.data?.enabled)
      } catch {
        return false
      }
    },
  })

  const tenantSummary = useQuery({
    queryKey: ['platform', 'tenant-summary', activeTenant?.id],
    enabled: !!activeTenant?.id,
    retry: false,
    queryFn: async () => {
      if (!activeTenant?.id) return null
      try {
        const { data } = await api.get<Result<TenantSummary>>(
          `/api/tenants/${activeTenant.id}/summary`
        )
        return data?.success ? data.data : null
      } catch {
        return null
      }
    },
  })

  const tenantMembers = useQuery({
    queryKey: ['platform', 'tenant-members', activeTenant?.slug],
    enabled: !!activeTenant?.slug,
    retry: false,
    queryFn: async () => {
      if (!activeTenant?.slug) return []
      try {
        const { data } = await api.get<
          Result<{ items?: PlatformUserSummary[] }>
        >('/api/user/', {
          params: { tenant: activeTenant.slug, p: 1, page_size: 50 },
        })
        return data?.success && Array.isArray(data.data?.items)
          ? data.data.items
          : []
      } catch {
        return []
      }
    },
  })

  const platformUsers = useQuery({
    queryKey: ['platform', 'users-picker'],
    enabled: !!activeTenant && memberSheet === 'assign',
    retry: false,
    queryFn: async () => {
      try {
        const { data } = await api.get<
          Result<{ items?: PlatformUserSummary[] }>
        >('/api/user/', {
          params: { p: 1, page_size: 100, scope: 'platform' },
        })
        return data?.success && Array.isArray(data.data?.items)
          ? data.data.items
          : []
      } catch {
        return []
      }
    },
  })

  const userOptions = useMemo<ComboboxInputOption[]>(
    () =>
      (platformUsers.data ?? []).map((u) => ({
        value: String(u.id),
        label: u.display_name
          ? `${u.display_name} (@${u.username}) #${u.id}`
          : `${u.username} #${u.id}`,
        description: u.email || undefined,
      })),
    [platformUsers.data]
  )

  const filteredTenants = useMemo(() => {
    const items = tenants.data?.items ?? []
    const q = searchTerm.trim().toLowerCase()
    return items.filter((item) => {
      if (statusFilter !== 'all' && String(item.status) !== statusFilter) {
        return false
      }
      if (!q) return true
      return (
        item.name.toLowerCase().includes(q) ||
        item.slug.toLowerCase().includes(q)
      )
    })
  }, [tenants.data?.items, searchTerm, statusFilter])

  const deploymentEnabled = deploymentSettings.data === true

  async function submit(
    event: FormEvent<HTMLFormElement>,
    action: (form: FormData) => Promise<void>
  ) {
    event.preventDefault()
    setSaving(true)
    try {
      await action(new FormData(event.currentTarget))
    } catch (error) {
      toast.error(getServerErrorMessage(error))
    } finally {
      setSaving(false)
    }
  }

  async function saveTenant(form: FormData) {
    const name = String(form.get('name'))
    if (tenantDialog === 'edit' && activeTenant) {
      const status = Number(form.get('status'))
      const { data } = await api.patch<Result<Tenant>>(
        `/api/tenants/${activeTenant.id}`,
        { name, status }
      )
      setSelected(requireServerSuccess(data).data)
    } else {
      const { data } = await api.post<Result<Tenant>>('/api/tenants', {
        name,
        slug: form.get('slug'),
      })
      setSelected(requireServerSuccess(data).data)
    }
    setTenantDialog(null)
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['platform', 'tenants'] }),
      queryClient.invalidateQueries({
        queryKey: ['platform', 'tenant-summary'],
      }),
    ])
    toast.success(t('Saved successfully'))
  }

  async function loadMemberships(id: string) {
    const trimmed = id.trim()
    if (!trimmed) return
    const { data } = await api.get<Result<Membership[]>>(
      `/api/user/${trimmed}/tenants`
    )
    setMemberships({
      userID: trimmed,
      entries: requireServerSuccess(data).data,
    })
  }

  async function assignUser(form: FormData) {
    if (!activeTenant) return
    const { data } = await api.put<Result<null>>(
      `/api/tenants/${activeTenant.id}/users/${userID}`,
      {
        role: Number(form.get('role')),
        group: form.get('group'),
        status: Number(form.get('status')),
      }
    )
    requireServerSuccess(data)
    await Promise.all([
      loadMemberships(userID),
      queryClient.invalidateQueries({
        queryKey: ['platform', 'tenant-summary', activeTenant.id],
      }),
      queryClient.invalidateQueries({
        queryKey: ['platform', 'tenant-members', activeTenant.slug],
      }),
    ])
    setMemberSheet(null)
    toast.success(t('Saved successfully'))
  }

  const entries =
    memberships?.userID === userID ? memberships.entries : undefined
  const membership = entries?.find(
    (entry) =>
      entry.tenant_id === activeTenant?.id && entry.membership_status !== 3
  )
  const removed = entries?.some(
    (entry) =>
      entry.tenant_id === activeTenant?.id && entry.membership_status === 3
  )

  async function removeUser() {
    if (!activeTenant || !membership) return
    const tenantId = activeTenant.id
    const tenantSlug = activeTenant.slug
    const targetUserID = userID
    setSaving(true)
    try {
      const proof = await verification.requestVerification({
        scope: 'admin.user.delete',
        context: { user_id: Number(targetUserID), tenant_id: tenantId },
        title: t('Remove user from tenant'),
        description: t(
          'Confirm your identity before accessing this sensitive action.'
        ),
      })
      if (!proof) return
      const { data } = await api.delete<Result<null>>(
        `/api/tenants/${tenantId}/users/${targetUserID}`,
        {
          headers: { 'X-Security-Proof': proof.proof_token },
          singleUseAuthorization: true,
        }
      )
      requireServerSuccess(data)
      setRemoveOpen(false)
      await Promise.all([
        loadMemberships(targetUserID),
        queryClient.invalidateQueries({ queryKey: ['platform', 'tenants'] }),
        queryClient.invalidateQueries({ queryKey: ['tenants'] }),
        queryClient.invalidateQueries({
          queryKey: ['platform', 'tenant-summary', tenantId],
        }),
        queryClient.invalidateQueries({
          queryKey: ['platform', 'tenant-members', tenantSlug],
        }),
      ])
      toast.success(t('Saved successfully'))
    } catch (error) {
      toast.error(getServerErrorMessage(error))
    } finally {
      setSaving(false)
    }
  }

  function buildTenantLink(path: string, slug: string) {
    const query = slug === 'default' ? '' : `?tenant=${encodeURIComponent(slug)}`
    if (typeof window === 'undefined') return `${path}${query}`
    return `${window.location.origin}${path}${query}`
  }

  function navigateToTenantPage(path: string, slug: string) {
    const query = slug === 'default' ? '' : `?tenant=${encodeURIComponent(slug)}`
    window.location.assign(`${path}${query}`)
  }

  const summaryData = tenantSummary.data
  const memberRows = tenantMembers.data ?? []

  const tenantWorkspace = (
    <div className='grid items-start gap-4 lg:grid-cols-[270px_minmax(0,1fr)]'>
      <Card className='min-w-0'>
        <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-3'>
          <CardTitle className='text-base'>{t('Tenant')}</CardTitle>
          <Button
            size='sm'
            variant='outline'
            disabled={saving}
            onClick={() => setTenantDialog('create')}
          >
            {t('Add tenant')}
          </Button>
        </CardHeader>
        <CardContent className='space-y-3'>
          <div className='space-y-2'>
            <Input
              value={searchTerm}
              onChange={(event) => setSearchTerm(event.target.value)}
              placeholder={t('Search tenants...')}
              aria-label={t('Search tenants...')}
            />
            <div className='bg-muted grid grid-cols-3 gap-1 rounded-lg p-1 text-xs'>
              {(
                [
                  { value: 'all', label: t('All') },
                  { value: '1', label: t('Enabled') },
                  { value: '2', label: t('Disabled') },
                ] as const
              ).map((option) => (
                <button
                  key={option.value}
                  type='button'
                  onClick={() => setStatusFilter(option.value)}
                  className={
                    statusFilter === option.value
                      ? 'bg-background text-foreground rounded-md py-1 font-medium shadow-xs'
                      : 'text-muted-foreground hover:text-foreground rounded-md py-1 font-medium'
                  }
                >
                  {option.label}
                </button>
              ))}
            </div>
          </div>

          {tenants.isPending && (
            <p className='text-muted-foreground text-sm'>{t('Loading...')}</p>
          )}
          <div className='flex flex-col gap-1.5'>
            {filteredTenants.map((tenant) => {
              const isSelected = tenant.id === activeTenant?.id
              return (
                <Button
                  key={tenant.id}
                  aria-label={tenant.name}
                  disabled={saving}
                  variant={isSelected ? 'secondary' : 'ghost'}
                  className='h-auto w-full justify-between px-3 py-2 text-left'
                  onClick={() => {
                    setSelected(tenant)
                    setUserID('')
                    setMemberships(undefined)
                    setEditingMember(undefined)
                    setMemberSheet(null)
                  }}
                >
                  <div className='min-w-0'>
                    <div className='truncate font-medium'>{tenant.name}</div>
                    <div className='text-muted-foreground truncate text-xs'>
                      {tenant.slug}
                    </div>
                  </div>
                  <Badge
                    variant={tenant.status === 1 ? 'outline' : 'destructive'}
                    className='ml-2 shrink-0'
                  >
                    {tenant.status === 1 ? t('Enabled') : t('Disabled')}
                  </Badge>
                </Button>
              )
            })}
          </div>
          {tenants.data && tenants.data.total > tenants.data.page_size && (
            <div className='flex items-center justify-between pt-2'>
              <Button
                size='sm'
                variant='outline'
                disabled={page === 1}
                onClick={() => setPage(page - 1)}
              >
                {t('Previous')}
              </Button>
              <Button
                size='sm'
                variant='outline'
                disabled={page * tenants.data.page_size >= tenants.data.total}
                onClick={() => setPage(page + 1)}
              >
                {t('Next')}
              </Button>
            </div>
          )}
        </CardContent>
      </Card>

      <div className='min-w-0 space-y-4'>
        {activeTenant ? (
          <>
            <Card>
              <CardHeader className='space-y-3'>
                <div className='flex flex-wrap items-start justify-between gap-3'>
                  <div className='min-w-0 space-y-1'>
                    <div className='flex flex-wrap items-center gap-2'>
                      <CardTitle className='text-base'>
                        {activeTenant.name}
                      </CardTitle>
                      <Badge variant='secondary' className='font-mono'>
                        {activeTenant.slug}
                      </Badge>
                      <Badge
                        variant={
                          activeTenant.status === 1 ? 'outline' : 'destructive'
                        }
                      >
                        {activeTenant.status === 1
                          ? t('Enabled')
                          : t('Disabled')}
                      </Badge>
                    </div>
                    {summaryData?.notice && (
                      <CardDescription className='line-clamp-2'>
                        {summaryData.notice}
                      </CardDescription>
                    )}
                  </div>
                  <div className='flex flex-wrap items-center gap-2'>
                    <Button
                      size='sm'
                      variant='outline'
                      disabled={saving}
                      onClick={() => setTenantDialog('edit')}
                    >
                      {t('Edit')}
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      onClick={() =>
                        navigateToTenantPage('/channels', activeTenant.slug)
                      }
                    >
                      {t('Manage channels')}
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      onClick={() =>
                        navigateToTenantPage(
                          '/system-settings',
                          activeTenant.slug
                        )
                      }
                    >
                      {t('Tenant settings')}
                    </Button>
                    <Button
                      size='sm'
                      variant='outline'
                      onClick={() =>
                        navigateToTenantPage('/usage-logs', activeTenant.slug)
                      }
                    >
                      {t('Usage Logs')}
                    </Button>
                  </div>
                </div>
                <div className='flex flex-wrap items-center gap-2 border-t pt-3 text-xs'>
                  <span className='text-muted-foreground'>
                    {t('Public links')}:
                  </span>
                  <div className='bg-muted/60 inline-flex items-center gap-1 rounded-md px-2 py-1'>
                    <span>{t('Model Pricing')}</span>
                    <CopyButton
                      size='sm'
                      value={buildTenantLink('/pricing', activeTenant.slug)}
                      aria-label={t('Model Pricing')}
                    />
                  </div>
                  <div className='bg-muted/60 inline-flex items-center gap-1 rounded-md px-2 py-1'>
                    <span>{t('Rankings')}</span>
                    <CopyButton
                      size='sm'
                      value={buildTenantLink('/rankings', activeTenant.slug)}
                      aria-label={t('Rankings')}
                    />
                  </div>
                </div>
              </CardHeader>
            </Card>

            {summaryData && (
              <div className='grid gap-3 sm:grid-cols-2 xl:grid-cols-4'>
                <Card>
                  <CardHeader className='pb-1'>
                    <CardDescription>{t('Tenant members')}</CardDescription>
                    <CardTitle className='text-2xl tabular-nums'>
                      {summaryData.member_count}
                    </CardTitle>
                  </CardHeader>
                  <CardContent className='text-muted-foreground text-xs'>
                    {t('Enabled')}: {summaryData.active_member_count}
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader className='pb-1'>
                    <CardDescription>
                      {t('Active / Total channels')}
                    </CardDescription>
                    <CardTitle className='text-2xl tabular-nums'>
                      {summaryData.enabled_channel_count} /{' '}
                      {summaryData.channel_count}
                    </CardTitle>
                  </CardHeader>
                  <CardContent className='text-muted-foreground text-xs'>
                    {t('Channels')}
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader className='pb-1'>
                    <CardDescription>{t('Active API keys')}</CardDescription>
                    <CardTitle className='text-2xl tabular-nums'>
                      {summaryData.active_token_count}
                    </CardTitle>
                  </CardHeader>
                  <CardContent className='text-muted-foreground text-xs'>
                    {activeTenant.slug}
                  </CardContent>
                </Card>
                <Card>
                  <CardHeader className='pb-1'>
                    <CardDescription>
                      {t('Wallet balance / Used')}
                    </CardDescription>
                    <CardTitle className='text-2xl tabular-nums'>
                      {formatQuota(summaryData.total_quota)}
                    </CardTitle>
                  </CardHeader>
                  <CardContent className='text-muted-foreground text-xs'>
                    {t('Used')}: {formatQuota(summaryData.total_used_quota)}
                  </CardContent>
                </Card>
              </div>
            )}

            <Card>
              <CardHeader className='flex flex-row items-center justify-between space-y-0'>
                <CardTitle className='text-base'>
                  {t('Tenant members')}
                </CardTitle>
                <Button
                  size='sm'
                  disabled={saving}
                  onClick={() => {
                    setEditingMember(undefined)
                    setUserID('')
                    setMemberships(undefined)
                    setMemberSheet('assign')
                  }}
                >
                  {t('Assign user to tenant')}
                </Button>
              </CardHeader>
              <CardContent>
                {memberRows.length === 0 ? (
                  <EmptyState
                    title={t('No members in this tenant.')}
                    className='min-h-[140px]'
                  />
                ) : (
                  <div className='overflow-x-auto'>
                    <table className='w-full border-collapse text-left text-xs'>
                      <thead>
                        <tr className='text-muted-foreground border-b'>
                          <th className='py-2 pr-3 font-medium'>{t('User')}</th>
                          <th className='py-2 pr-3 font-medium'>{t('Role')}</th>
                          <th className='py-2 pr-3 font-medium'>
                            {t('Group')}
                          </th>
                          <th className='py-2 pr-3 font-medium'>
                            {t('Balance')}
                          </th>
                          <th className='py-2 pr-3 font-medium'>
                            {t('Status')}
                          </th>
                          <th className='py-2 text-right font-medium'>
                            {t('Actions')}
                          </th>
                        </tr>
                      </thead>
                      <tbody className='divide-y'>
                        {memberRows.map((member) => (
                          <tr key={member.id}>
                            <td className='py-2.5 pr-3'>
                              <div className='font-medium'>
                                {member.username}{' '}
                                <span className='text-muted-foreground'>
                                  #{member.id}
                                </span>
                              </div>
                              {member.display_name && (
                                <div className='text-muted-foreground'>
                                  {member.display_name}
                                </div>
                              )}
                            </td>
                            <td className='py-2.5 pr-3'>
                              <Badge variant='secondary'>
                                {t(getRoleLabelKey(member.role ?? ROLE.USER))}
                              </Badge>
                            </td>
                            <td className='py-2.5 pr-3 font-mono'>
                              {member.group || 'default'}
                            </td>
                            <td className='py-2.5 pr-3 tabular-nums'>
                              {formatQuota(member.quota ?? 0)}
                            </td>
                            <td className='py-2.5 pr-3'>
                              <Badge
                                variant={
                                  member.status === 1
                                    ? 'outline'
                                    : 'destructive'
                                }
                              >
                                {member.status === 1
                                  ? t('Enabled')
                                  : t('Disabled')}
                              </Badge>
                            </td>
                            <td className='py-2.5 text-right'>
                              <Button
                                type='button'
                                size='sm'
                                variant='ghost'
                                disabled={saving}
                                onClick={() => {
                                  const nextId = String(member.id)
                                  setEditingMember(member)
                                  setUserID(nextId)
                                  setMemberships(undefined)
                                  setMemberSheet('edit')
                                  void loadMemberships(nextId).catch(
                                    () => undefined
                                  )
                                }}
                              >
                                {t('Edit')}
                              </Button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </CardContent>
            </Card>
          </>
        ) : (
          !tenants.isPending && (
            <EmptyState
              title={t('Tenant')}
              className='min-h-[240px]'
              action={
                <Button size='sm' onClick={() => setTenantDialog('create')}>
                  {t('Add tenant')}
                </Button>
              }
            />
          )
        )}
      </div>
    </div>
  )

  return (
    <>
      <SectionPageLayout>
        <SectionPageLayout.Title>{t('Manage tenants')}</SectionPageLayout.Title>
        <SectionPageLayout.Content>
          <div className='space-y-4'>
            {tenants.error && (
              <p role='alert' className='text-destructive text-sm'>
                {getServerErrorMessage(tenants.error)}
              </p>
            )}

            {deploymentEnabled ? (
              <Tabs defaultValue='tenants' className='space-y-4'>
                <TabsList>
                  <TabsTrigger value='tenants'>
                    {t('Manage tenants')}
                  </TabsTrigger>
                  <TabsTrigger value='reconciliation'>
                    {t('External deployment reconciliation')}
                  </TabsTrigger>
                </TabsList>
                <TabsContent value='tenants'>{tenantWorkspace}</TabsContent>
                <TabsContent value='reconciliation'>
                  <DeploymentReconciliationSection
                    tenants={tenants.data?.items ?? []}
                  />
                </TabsContent>
              </Tabs>
            ) : (
              tenantWorkspace
            )}
          </div>
        </SectionPageLayout.Content>
      </SectionPageLayout>

      <Dialog
        open={tenantDialog !== null}
        onOpenChange={(open) => {
          if (!open) setTenantDialog(null)
        }}
      >
        <DialogContent className='sm:max-w-md'>
          <DialogHeader>
            <DialogTitle>
              {tenantDialog === 'edit' && activeTenant
                ? activeTenant.name
                : t('Add tenant')}
            </DialogTitle>
            {tenantDialog === 'edit' && activeTenant && (
              <DialogDescription className='font-mono'>
                {activeTenant.slug}
              </DialogDescription>
            )}
          </DialogHeader>
          <form
            id='tenant-editor-form'
            key={
              tenantDialog === 'edit' && activeTenant ? activeTenant.id : 'new'
            }
            className='space-y-4'
            onSubmit={(event) => void submit(event, saveTenant)}
          >
            <div className='min-w-0 space-y-1.5'>
              <Label htmlFor='tenant-name'>{t('Name')}</Label>
              <Input
                id='tenant-name'
                name='name'
                maxLength={255}
                defaultValue={
                  tenantDialog === 'edit' ? activeTenant?.name : undefined
                }
                required
              />
            </div>
            <div className='min-w-0 space-y-1.5'>
              <Label htmlFor='tenant-slug'>{t('Tenant slug')}</Label>
              <Input
                id='tenant-slug'
                name='slug'
                maxLength={64}
                pattern='[a-z0-9]+(?:-[a-z0-9]+)*'
                defaultValue={
                  tenantDialog === 'edit' ? activeTenant?.slug : undefined
                }
                disabled={tenantDialog === 'edit'}
                required
              />
            </div>
            {tenantDialog === 'edit' && activeTenant && (
              <Status initial={activeTenant.status} id='tenant-status' />
            )}
          </form>
          <DialogFooter>
            <Button
              type='button'
              variant='outline'
              disabled={saving}
              onClick={() => setTenantDialog(null)}
            >
              {t('Cancel')}
            </Button>
            <Button type='submit' form='tenant-editor-form' disabled={saving}>
              {t('Save')}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Sheet
        open={memberSheet !== null}
        onOpenChange={(open) => {
          if (!open) {
            setMemberSheet(null)
            setEditingMember(undefined)
          }
        }}
      >
        <SheetContent className='flex flex-col sm:max-w-md'>
          <SheetHeader className='border-b'>
            <SheetTitle>
              {memberSheet === 'edit' ? t('Edit') : t('Assign user to tenant')}
            </SheetTitle>
            {activeTenant && (
              <SheetDescription>
                {activeTenant.name} ({activeTenant.slug})
              </SheetDescription>
            )}
          </SheetHeader>

          <div className='flex-1 space-y-4 overflow-y-auto px-4'>
            {memberSheet === 'assign' && (
              <form
                className='flex items-end gap-2'
                onSubmit={(event) =>
                  void submit(event, () => loadMemberships(userID))
                }
              >
                <div className='min-w-0 flex-1 space-y-1.5'>
                  <Label htmlFor='tenant-user-id'>{t('User ID')}</Label>
                  <ComboboxInput
                    id='tenant-user-id'
                    options={userOptions}
                    value={userID}
                    allowCustomValue
                    openOnFocus
                    disabled={saving}
                    placeholder={t('Search')}
                    onValueChange={(nextValue) => {
                      setUserID(nextValue)
                      setMemberships(undefined)
                      if (userOptions.some((opt) => opt.value === nextValue)) {
                        void loadMemberships(nextValue).catch(() => undefined)
                      }
                    }}
                  />
                </div>
                <Button type='submit' variant='outline' disabled={saving}>
                  {t('Search')}
                </Button>
              </form>
            )}

            {memberSheet === 'edit' && editingMember && (
              <div className='bg-muted/40 flex items-center justify-between rounded-lg border px-3 py-2.5 text-xs'>
                <div className='min-w-0'>
                  <div className='truncate font-medium'>
                    {editingMember.username}{' '}
                    <span className='text-muted-foreground'>
                      #{editingMember.id}
                    </span>
                  </div>
                  {editingMember.display_name && (
                    <div className='text-muted-foreground truncate'>
                      {editingMember.display_name}
                    </div>
                  )}
                </div>
                <div className='text-muted-foreground shrink-0 tabular-nums'>
                  {t('Balance')}: {formatQuota(editingMember.quota ?? 0)}
                </div>
              </div>
            )}

            {memberSheet === 'edit' && !entries && (
              <p className='text-muted-foreground text-sm'>{t('Loading...')}</p>
            )}

            {entries && activeTenant && (
              <form
                id='tenant-member-form'
                key={`${activeTenant.id}:${userID}:${membership?.membership_status ?? 3}`}
                className='space-y-4'
                onSubmit={(event) => void submit(event, assignUser)}
              >
                <div className='min-w-0 space-y-1.5'>
                  <Label htmlFor='tenant-user-role'>{t('Role')}</Label>
                  <Select
                    name='role'
                    defaultValue={String(membership?.role ?? ROLE.USER)}
                  >
                    <SelectTrigger id='tenant-user-role' className='w-full'>
                      <SelectValue>
                        {(val) => t(getRoleLabelKey(Number(val ?? ROLE.USER)))}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {[ROLE.USER, ROLE.ADMIN, ROLE.SUPER_ADMIN].map((role) => (
                        <SelectItem key={role} value={String(role)}>
                          {t(getRoleLabelKey(role))}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
                <div className='min-w-0 space-y-1.5'>
                  <Label htmlFor='tenant-user-group'>{t('Group')}</Label>
                  <Input
                    id='tenant-user-group'
                    name='group'
                    maxLength={64}
                    defaultValue={membership?.group ?? 'default'}
                    required
                  />
                </div>
                <Status
                  initial={membership?.membership_status ?? 1}
                  id='tenant-user-status'
                />
                {removed && (
                  <div>
                    <Badge variant='destructive'>{t('Removed')}</Badge>
                  </div>
                )}
              </form>
            )}
          </div>

          <SheetFooter className='border-t sm:flex-row sm:justify-between'>
            <div>
              {membership && (
                <Button
                  type='button'
                  variant='destructive'
                  disabled={saving}
                  onClick={() => setRemoveOpen(true)}
                >
                  {t('Remove')}
                </Button>
              )}
            </div>
            <div className='flex gap-2'>
              <Button
                type='button'
                variant='outline'
                disabled={saving}
                onClick={() => {
                  setMemberSheet(null)
                  setEditingMember(undefined)
                }}
              >
                {t('Cancel')}
              </Button>
              {entries && (
                <Button
                  type='submit'
                  form='tenant-member-form'
                  disabled={saving}
                >
                  {t('Save')}
                </Button>
              )}
            </div>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <ConfirmDialog
        open={removeOpen && !verification.isActive}
        onOpenChange={setRemoveOpen}
        title={t('Remove user from tenant')}
        desc={
          <>
            <p>
              {activeTenant?.name} · {t('User ID')}: {userID}
            </p>
            <p>
              {t(
                'The account and history are preserved. Tenant API keys will be revoked.'
              )}
            </p>
          </>
        }
        confirmText={t('Remove')}
        destructive
        isLoading={saving}
        handleConfirm={removeUser}
      />
      <SecureVerificationDialog {...verification.dialogProps} />
    </>
  )
}

function Status({ initial, id }: { initial: number; id: string }) {
  const { t } = useTranslation()
  return (
    <div className='min-w-0 space-y-1.5'>
      <Label htmlFor={id}>{t('Status')}</Label>
      <Select name='status' defaultValue={String(initial)}>
        <SelectTrigger id={id} className='w-full'>
          <SelectValue>
            {(val) => (val === '2' ? t('Disabled') : t('Enabled'))}
          </SelectValue>
        </SelectTrigger>
        <SelectContent>
          <SelectItem value='1'>{t('Enabled')}</SelectItem>
          <SelectItem value='2'>{t('Disabled')}</SelectItem>
        </SelectContent>
      </Select>
    </div>
  )
}
