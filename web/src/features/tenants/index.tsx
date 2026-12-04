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
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import {
  SecureVerificationDialog,
  useSecureVerification,
} from '@/features/auth/secure-verification'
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
}

export function TenantManagement() {
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [page, setPage] = useState(1)
  const [selected, setSelected] = useState<Tenant>()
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

  const platformUsers = useQuery({
    queryKey: ['platform', 'users-picker'],
    enabled: !!selected,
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
    if (selected) {
      const status = Number(form.get('status'))
      const { data } = await api.patch<Result<Tenant>>(
        `/api/tenants/${selected.id}`,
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
    await queryClient.invalidateQueries({ queryKey: ['platform', 'tenants'] })
    toast.success(t('Saved successfully'))
  }

  async function loadMemberships(id: string) {
    if (!id.trim()) return
    const { data } = await api.get<Result<Membership[]>>(
      `/api/user/${id.trim()}/tenants`
    )
    setMemberships({ userID: id.trim(), entries: requireServerSuccess(data).data })
  }

  async function assignUser(form: FormData) {
    if (!selected) return
    const { data } = await api.put<Result<null>>(
      `/api/tenants/${selected.id}/users/${userID}`,
      {
        role: Number(form.get('role')),
        group: form.get('group'),
        status: Number(form.get('status')),
      }
    )
    requireServerSuccess(data)
    await loadMemberships(userID)
    toast.success(t('Saved successfully'))
  }

  const entries =
    memberships?.userID === userID ? memberships.entries : undefined
  const membership = entries?.find(
    (entry) => entry.tenant_id === selected?.id && entry.membership_status !== 3
  )
  const removed = entries?.some(
    (entry) => entry.tenant_id === selected?.id && entry.membership_status === 3
  )

  async function removeUser() {
    if (!selected || !membership) return
    const tenantId = selected.id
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
      ])
      toast.success(t('Saved successfully'))
    } catch (error) {
      toast.error(getServerErrorMessage(error))
    } finally {
      setSaving(false)
    }
  }

  const tenantWorkspace = (
    <div className='grid items-start gap-4 lg:grid-cols-[260px_minmax(0,1fr)]'>
      <Card className='min-w-0'>
        <CardHeader className='flex flex-row items-center justify-between space-y-0 pb-3'>
          <CardTitle className='text-base'>{t('Tenant')}</CardTitle>
          <Button
            size='sm'
            variant={!selected ? 'default' : 'outline'}
            disabled={saving}
            onClick={() => setSelected(undefined)}
          >
            {t('Add tenant')}
          </Button>
        </CardHeader>
        <CardContent className='space-y-2'>
          {tenants.isPending && (
            <p className='text-muted-foreground text-sm'>{t('Loading...')}</p>
          )}
          <div className='flex flex-col gap-1.5'>
            {tenants.data?.items.map((tenant) => {
              const isSelected = tenant.id === selected?.id
              return (
                <Button
                  key={tenant.id}
                  aria-label={tenant.name}
                  disabled={saving}
                  variant={isSelected ? 'secondary' : 'ghost'}
                  className='h-auto w-full justify-between px-3 py-2 text-left'
                  onClick={() => setSelected(tenant)}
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
        <Card>
          <CardHeader>
            <CardTitle className='text-base'>
              {selected ? selected.name : t('Add tenant')}
            </CardTitle>
            {selected && <CardDescription>{selected.slug}</CardDescription>}
          </CardHeader>
          <CardContent>
            <form
              key={selected?.id ?? 'new'}
              className='grid gap-4 sm:grid-cols-2'
              onSubmit={(event) => void submit(event, saveTenant)}
            >
              <div className='min-w-0 space-y-1.5'>
                <Label htmlFor='tenant-name'>{t('Name')}</Label>
                <Input
                  id='tenant-name'
                  name='name'
                  maxLength={255}
                  defaultValue={selected?.name}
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
                  defaultValue={selected?.slug}
                  disabled={!!selected}
                  required
                />
              </div>
              {selected && (
                <Status initial={selected.status} id='tenant-status' />
              )}
              <div className='sm:col-span-2'>
                <Button type='submit' disabled={saving}>
                  {t('Save')}
                </Button>
              </div>
            </form>
          </CardContent>
        </Card>

        {selected && (
          <Card>
            <CardHeader>
              <CardTitle className='text-base'>
                {t('Assign user to tenant')}
              </CardTitle>
            </CardHeader>
            <CardContent className='space-y-4'>
              <form
                className='flex flex-wrap items-end gap-3'
                onSubmit={(event) =>
                  void submit(event, () => loadMemberships(userID))
                }
              >
                <div className='min-w-[220px] flex-1 space-y-1.5 sm:max-w-sm'>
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

              {entries && (
                <form
                  key={`${selected.id}:${userID}:${membership?.membership_status ?? 3}`}
                  className='grid gap-4 border-t pt-4 sm:grid-cols-2'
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
                        {[ROLE.USER, ROLE.ADMIN, ROLE.SUPER_ADMIN].map(
                          (role) => (
                            <SelectItem key={role} value={String(role)}>
                              {t(getRoleLabelKey(role))}
                            </SelectItem>
                          )
                        )}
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
                    <div className='flex items-end sm:col-span-2'>
                      <Badge variant='destructive'>{t('Removed')}</Badge>
                    </div>
                  )}
                  <div className='flex gap-2 sm:col-span-2'>
                    <Button type='submit' disabled={saving}>
                      {t('Save')}
                    </Button>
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
                </form>
              )}
            </CardContent>
          </Card>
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

      <ConfirmDialog
        open={removeOpen && !verification.isActive}
        onOpenChange={setRemoveOpen}
        title={t('Remove user from tenant')}
        desc={
          <>
            <p>
              {selected?.name} · {t('User ID')}: {userID}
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
