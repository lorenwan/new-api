import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/http-client'

import { DeploymentReconciliationSection } from '../components/deployment-reconciliation-section'

afterEach(() => vi.restoreAllMocks())

it('renders failed reconciliation records and triggers manual and auto reconciliation', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        items: [
          {
            id: 12,
            tenant_id: 2,
            user_id: 5,
            provider: 'io.net',
            resource_name: 'tenant-b-gpu',
            external_deployment_id: 'dep-failed-12',
            status: 'bind_failed',
            error_message: 'local db error',
            created_at: 1700000000,
            updated_at: 1700000000,
          },
        ],
        total: 1,
        page: 1,
        page_size: 10,
      },
    },
  })

  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: { reconciled_count: 1, reconciled_ids: [12], skipped: [] },
    },
  })

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  const user = userEvent.setup()

  render(
    <QueryClientProvider client={client}>
      <DeploymentReconciliationSection
        tenants={[
          {
            id: 2,
            slug: 'tenant-b',
            name: 'Tenant B',
            status: 1,
            is_default: false,
            role: 10,
          },
        ]}
      />
    </QueryClientProvider>
  )

  expect(await screen.findByText('dep-failed-12')).toBeInTheDocument()

  await user.click(screen.getByRole('button', { name: 'Select' }))
  await user.click(
    screen.getByRole('button', { name: 'Bind deployment to tenant' })
  )

  await waitFor(() =>
    expect(post).toHaveBeenCalledWith('/api/tenants/deployments/reconcile', {
      reconcile_id: 12,
      tenant_id: 2,
      external_deployment_id: 'dep-failed-12',
      resource_name: 'tenant-b-gpu',
    })
  )

  await user.click(screen.getByRole('button', { name: 'Auto reconcile' }))
  await waitFor(() =>
    expect(post).toHaveBeenCalledWith(
      '/api/tenants/deployments/reconcile/auto',
      {}
    )
  )
})
