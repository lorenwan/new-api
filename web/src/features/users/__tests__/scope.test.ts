import { beforeEach, describe, expect, it, vi } from 'vitest'

import { getUsers, searchUsers } from '../api'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { get } }))

describe('user management scope', () => {
  beforeEach(() => {
    get.mockReset()
    get.mockResolvedValue({ data: { success: true } })
  })

  it('sends the selected tenant with list and search requests', async () => {
    await getUsers({}, { tenant: 'acme' })
    expect(get).toHaveBeenCalledWith('/api/user/', {
      params: expect.objectContaining({ tenant: 'acme' }),
    })
    await searchUsers({ keyword: 'alice' }, { tenant: 'acme' })
    expect(get.mock.calls[1][0]).toContain('tenant=acme')
  })

  it('sends platform scope without a tenant for global users', async () => {
    await getUsers({}, { scope: 'platform' })
    expect(get).toHaveBeenCalledWith('/api/user/', {
      params: expect.objectContaining({ scope: 'platform' }),
    })
    expect(get.mock.calls[0][1].params).not.toHaveProperty('tenant')
  })
})
