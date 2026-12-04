import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/http-client'

import { TenantManagement } from '../index'

afterEach(() => vi.restoreAllMocks())

it('verifies the tenant and user before removal and refreshes membership', async () => {
  let removed = false
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/tenants')
      {return {
        data: {
          success: true,
          data: {
            items: [{ id: 4, slug: 'acme', name: 'Acme', status: 1 }],
            total: 1,
            page_size: 10,
          },
        },
      }}
    if (url === '/api/deployments/settings')
      {return {
        data: {
          success: true,
          data: { enabled: false },
        },
      }}
    if (url === '/api/tenants/4/summary')
      {return {
        data: {
          success: true,
          data: {
            member_count: removed ? 0 : 1,
            active_member_count: removed ? 0 : 1,
            channel_count: 2,
            enabled_channel_count: 1,
            active_token_count: 3,
            total_quota: 5000000,
            total_used_quota: 500000,
            notice: 'Acme notice',
          },
        },
      }}
    if (url === '/api/user/')
      {return {
        data: {
          success: true,
          data: {
            items: [
              { id: 7, username: 'alice', display_name: 'Alice', role: 1, group: 'default', quota: 5000000, status: 1 },
            ],
          },
        },
      }}
    if (url === '/api/user/7/tenants')
      {return {
        data: {
          success: true,
          data: [
            {
              tenant_id: 4,
              role: 1,
              group: 'default',
              membership_status: removed ? 3 : 1,
            },
          ],
        },
      }}
    if (url === '/api/verify/methods')
      {return {
        data: {
          success: true,
          data: {
            scope: 'admin.user.delete',
            methods: [{ method: 'session', available: true }],
            oauth_providers: [],
            password_encryption_enabled: false,
          },
        },
      }}
    throw new Error(`Unexpected GET ${url}`)
  })
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: {
        proof_token: 'proof',
        scope: 'admin.user.delete',
        method: 'session',
        expires_at: Math.floor(Date.now() / 1000) + 60,
      },
    },
  })
  const del = vi.spyOn(api, 'delete').mockImplementation(async () => {
    removed = true
    return { data: { success: true } }
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()
  render(
    <QueryClientProvider client={client}>
      <TenantManagement />
    </QueryClientProvider>
  )

  await user.click(await screen.findByRole('button', { name: 'Acme' }))
  expect(
    screen.queryByRole('tab', { name: 'External deployment reconciliation' })
  ).not.toBeInTheDocument()
  await user.click(
    screen.getByRole('button', { name: 'Assign user to tenant' })
  )
  await user.type(await screen.findByLabelText('User ID'), '7')
  await user.click(screen.getByRole('button', { name: 'Search' }))
  await user.click(await screen.findByRole('button', { name: 'Remove' }))
  const dialog = screen.getByRole('alertdialog')
  expect(
    within(dialog).getByText(
      'The account and history are preserved. Tenant API keys will be revoked.'
    )
  ).toBeInTheDocument()
  await user.click(within(dialog).getByRole('button', { name: 'Remove' }))

  await waitFor(() =>
    expect(del).toHaveBeenCalledWith(
      '/api/tenants/4/users/7',
      expect.objectContaining({
        headers: { 'X-Security-Proof': 'proof' },
        singleUseAuthorization: true,
      })
    )
  )
  expect(get).toHaveBeenCalledWith(
    '/api/verify/methods',
    expect.objectContaining({
      params: { scope: 'admin.user.delete', tenant_id: 4 },
    })
  )
  expect(post).toHaveBeenCalledWith(
    '/api/verify',
    expect.objectContaining({
      scope: 'admin.user.delete',
      context: { user_id: 7, tenant_id: 4 },
    }),
    expect.anything()
  )
  expect(await screen.findByText('Removed')).toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Remove' })
  ).not.toBeInTheDocument()
})

it('edits tenant via dialog and edits member via sheet without inline forms', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/tenants') {
      return {
        data: {
          success: true,
          data: {
            items: [{ id: 4, slug: 'acme', name: 'Acme', status: 1 }],
            total: 1,
            page_size: 10,
          },
        },
      }
    }
    if (url === '/api/deployments/settings') {
      return { data: { success: true, data: { enabled: false } } }
    }
    if (url === '/api/tenants/4/summary') {
      return {
        data: {
          success: true,
          data: {
            member_count: 1,
            active_member_count: 1,
            channel_count: 2,
            enabled_channel_count: 1,
            active_token_count: 3,
            total_quota: 5000000,
            total_used_quota: 500000,
            notice: 'Acme notice',
          },
        },
      }
    }
    if (url === '/api/user/') {
      return {
        data: {
          success: true,
          data: {
            items: [
              {
                id: 7,
                username: 'alice',
                display_name: 'Alice',
                role: 1,
                group: 'default',
                quota: 5000000,
                status: 1,
              },
            ],
          },
        },
      }
    }
    if (url === '/api/user/7/tenants') {
      return {
        data: {
          success: true,
          data: [
            {
              tenant_id: 4,
              role: 1,
              group: 'default',
              membership_status: 1,
            },
          ],
        },
      }
    }
    throw new Error(`Unexpected GET ${url}`)
  })
  const patch = vi.spyOn(api, 'patch').mockResolvedValue({
    data: {
      success: true,
      data: { id: 4, slug: 'acme', name: 'Acme Updated', status: 1 },
    },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()
  render(
    <QueryClientProvider client={client}>
      <TenantManagement />
    </QueryClientProvider>
  )

  await screen.findByRole('button', { name: 'Assign user to tenant' })
  expect(
    screen.queryByRole('button', { name: 'Save' })
  ).not.toBeInTheDocument()

  const editButtons = await screen.findAllByRole('button', { name: 'Edit' })
  await user.click(editButtons[0])
  const dialog = await screen.findByRole('dialog')
  const nameInput = within(dialog).getByLabelText('Name')
  await user.clear(nameInput)
  await user.type(nameInput, 'Acme Updated')
  await user.click(within(dialog).getByRole('button', { name: 'Save' }))

  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith('/api/tenants/4', {
      name: 'Acme Updated',
      status: 1,
    })
  )
  await waitFor(() =>
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  )

  const table = screen.getByRole('table')
  await user.click(within(table).getByRole('button', { name: 'Edit' }))
  const sheet = await screen.findByRole('dialog')
  expect(within(sheet).getByText('#7')).toBeInTheDocument()
  expect(await within(sheet).findByLabelText('Group')).toHaveValue('default')
})
