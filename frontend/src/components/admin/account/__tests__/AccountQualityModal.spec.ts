import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { apiClient } from '@/api/client'
import type { AccountListItem } from '@/types'
import AccountQualityModal from '../AccountQualityModal.vue'

vi.mock('@/api/client', () => ({ apiClient: { get: vi.fn(), post: vi.fn() } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const account = { id: 8, platform: 'openai', type: 'oauth', schedulable: false, status: 'active', group_ids: [2, 3] } as AccountListItem
const target = { account_id: 8, group_id: 2 }
const task = { id: 'test-8', type: 'candy', target }
const empty = { active: [], candy: {} }
const row = { ...target, run_id: task.id, model: 'gpt-6.3-astra', effort: 'high', time: '2026-12-16T02:08:15Z', ok: true, answer: '21', status: 'completed' }
const get = vi.mocked(apiClient.get)
const post = vi.mocked(apiClient.post)
const mountPanel = async (a = account) => {
  const wrapper = mount(AccountQualityModal, {
    props: { account: a },
    global: { stubs: {
      BaseDialog: { template: '<section><slot /><slot name="footer" /></section>' },
      RouterLink: true, Icon: true
    } }
  })
  await flushPromises()
  return wrapper
}
const selector = '[data-testid="quality-start"]'
enableAutoUnmount(afterEach)

describe('AccountQualityModal', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    vi.resetAllMocks()
  })
  afterEach(() => vi.useRealTimers())

  it('only tests the selected paused account once and ignores other accounts and older runs', async () => {
    get.mockResolvedValueOnce({ data: empty })
      .mockResolvedValueOnce({ data: { active: [task], candy: {} } })
      .mockResolvedValueOnce({ data: { active: [], candy: {
        8: [row, { ...row, run_id: 'old', answer: 'stale' }],
        9: [{ ...row, account_id: 9, answer: 'unrelated' }]
      } } })
    post.mockResolvedValueOnce({ data: { started: [task] } })
    const w = await mountPanel()
    expect(w.text()).toContain('quality.paused')
    expect(post).not.toHaveBeenCalled()
    await Promise.all([w.get(selector).trigger('click'), w.get(selector).trigger('click')])
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith('/admin/codex-eval/start', {
      type: 'candy', targets: [target], model: 'gpt-6.3-astra', effort: 'high', runs: 1
    })
    expect(w.text()).toContain('quality.running')
    await vi.advanceTimersByTimeAsync(1800)
    expect(w.text()).toContain('quality.correct')
    expect(w.text()).not.toMatch(/stale|unrelated/)
    expect(account.schedulable).toBe(false)
  })

  it('allows candy during manual pelican and fingerprint tests', async () => {
    const active = ['pelican', 'fingerprint'].map(type => ({ id: type, type, target }))
    get.mockResolvedValueOnce({ data: { active, candy: {} } })
      .mockResolvedValueOnce({ data: { active, candy: { 8: [row] } } })
    post.mockResolvedValueOnce({ data: { started: [task] } })
    const w = await mountPanel()
    await w.get(selector).trigger('click')
    await flushPromises()
    expect(post).toHaveBeenCalledTimes(1)
    expect(w.text()).toContain('quality.correct')
    expect(w.get(selector).attributes('disabled')).toBeUndefined()
  })

  it.each([
    [{ ...account, group_ids: [] }, empty],
    [{ ...account, status: 'error' as const }, empty],
    [{ ...account, rate_limit_reset_at: '2099-01-01T00:00:00Z' }, empty],
    [account, { active: [task], candy: {} }],
    [account, { active: [{ ...task, type: 'siwc' }], candy: {} }],
    [account, { active: [{ ...task, type: 'fingerprint', exclusive: true }], candy: {} }]
  ])('blocks unavailable and busy targets', async (a, state) => {
    get.mockResolvedValueOnce({ data: state })
    const w = await mountPanel(a)
    expect(w.get(selector).attributes('disabled')).toBeDefined()
    expect(post).not.toHaveBeenCalled()
    w.unmount()
    await vi.advanceTimersByTimeAsync(5000)
    expect(get).toHaveBeenCalledTimes(1)
  })

  it('does not display another account as a completed test', async () => {
    get.mockResolvedValueOnce({ data: empty })
    post.mockResolvedValueOnce({ data: { started: [{ id: 'other', target: { ...target, account_id: 9 } }] } })
    const w = await mountPanel()
    await w.get(selector).trigger('click')
    await flushPromises()
    expect(w.text()).toContain('quality.problem')
    expect(w.text()).not.toContain('quality.correct')
  })

  it('keeps failed requests separate from wrong answers and hides raw errors', async () => {
    get.mockResolvedValueOnce({ data: { active: [], candy: { 8: [{ ...row, status: 'failed', error: 'internal error detail', answer: '', ok: false }] } } })
    const w = await mountPanel()
    expect(w.text()).toContain('quality.failed')
    expect(w.text()).not.toMatch(/incorrect|internal error detail/)
  })
})
