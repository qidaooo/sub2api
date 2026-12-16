<template>
  <BaseDialog :show="true" :title="t('admin.accounts.quality.title') + ' #' + account.id" @close="emit('close')">
    <div class="space-y-4 text-sm text-gray-700 dark:text-gray-200">
      <div class="rounded-xl bg-gray-50 p-4 dark:bg-dark-700">
        <div class="break-all font-semibold">{{ account.name }}</div>
        <p class="mt-1 font-mono text-xs text-gray-500 dark:text-gray-400">{{ model }} · {{ effort }}</p>
        <p v-if="!account.schedulable" class="mt-2 text-xs text-amber-700 dark:text-amber-300">
          {{ t('admin.accounts.quality.paused') }}
        </p>
      </div>
      <p>{{ t('admin.accounts.quality.scope') }}</p>
      <div aria-live="polite" role="status">
        <p v-if="error" class="text-amber-700 dark:text-amber-300">{{ t('admin.accounts.quality.problem') }}</p>
        <p v-else-if="pending || running" class="flex items-center gap-2">
          <Icon name="refresh" size="sm" class="shrink-0 animate-spin" />
          {{ t(running ? 'admin.accounts.quality.running' : 'admin.accounts.quality.loading') }}
        </p>
        <p v-else-if="blocked" class="text-amber-700 dark:text-amber-300">{{ t('admin.accounts.quality.blocked') }}</p>
        <div v-if="result && !running && !error" class="space-y-2 rounded-xl border border-gray-200 p-4 dark:border-dark-600">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <span class="font-medium">{{ t(runID ? 'admin.accounts.quality.current' : 'admin.accounts.quality.last') }}</span>
            <span class="font-semibold" :class="verdictClass">{{ verdict }}</span>
          </div>
          <p class="text-xs text-gray-500 dark:text-gray-400">
            {{ new Date(result.time).toLocaleString() }} · {{ result.model }} · {{ result.effort }}
          </p>
          <p v-if="result.answer" class="max-h-40 overflow-auto whitespace-pre-wrap break-words text-sm" dir="auto">{{ result.answer }}</p>
        </div>
      </div>
      <p class="text-xs leading-relaxed text-gray-500 dark:text-gray-400">{{ t('admin.accounts.quality.note') }}</p>
    </div>
    <template #footer>
      <div class="flex w-full flex-wrap items-center justify-between gap-3">
        <RouterLink class="text-sm text-primary-600 hover:underline dark:text-primary-400" to="/admin/codex-eval">
          {{ t('admin.accounts.quality.history') }}
        </RouterLink>
        <button v-if="error" class="btn btn-secondary" type="button" @click="refresh">
          {{ t('admin.accounts.quality.retry') }}
        </button>
        <button v-else class="btn btn-primary" data-testid="quality-start" type="button" :disabled="pending || running || blocked" @click="start">
          {{ t('admin.accounts.quality.start') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import type { AccountListItem } from '@/types'

type Target = { account_id: number; group_id: number }
type Task = { id: string; target: Target; type: string; exclusive?: boolean }
type Result = Target & {
  run_id: string
  status: string
  model: string
  effort: string
  time: string
  ok: boolean
  answer?: string
  error?: string
  skipped?: boolean
}
type State = { active: Task[]; candy: Record<string, Result[]>; storage_error?: string }

const props = defineProps<{ account: AccountListItem }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const model = 'gpt-6.3-astra'
const effort = 'high'
const target = { account_id: props.account.id, group_id: props.account.group_ids?.find(id => id > 0) ?? 0 }
const blocked = computed(() => {
  const a = props.account
  return !target.group_id || a.status !== 'active' ||
    [a.rate_limit_reset_at, a.overload_until, a.temp_unschedulable_until].some(until => until && Date.parse(until) > Date.now())
})
const pending = ref(true)
const running = ref(false)
const error = ref(false)
const runID = ref('')
const result = ref<Result>()
const controller = new AbortController()
let timer: ReturnType<typeof setTimeout> | undefined

const graded = computed(() => result.value?.status === 'completed' && !result.value.error && !result.value.skipped)
const verdict = computed(() => {
  if (graded.value) return t(result.value?.ok ? 'admin.accounts.quality.correct' : 'admin.accounts.quality.incorrect')
  return t(result.value?.status === 'ungraded' ? 'admin.accounts.quality.ungraded' : 'admin.accounts.quality.failed')
})
const verdictClass = computed(() => !graded.value ? 'text-gray-500' : result.value?.ok
  ? 'text-emerald-700 dark:text-emerald-400' : 'text-amber-700 dark:text-amber-400')

async function refresh() {
  clearTimeout(timer)
  pending.value = true
  error.value = false
  try {
    const { data } = await apiClient.get<State>('/admin/codex-eval/state', { signal: controller.signal })
    if (controller.signal.aborted) return
    if (data.storage_error) throw new Error('history')
    const active = data.active.some(task => task.target.account_id === target.account_id &&
      (task.type === 'candy' || task.type === 'siwc' || task.exclusive))
    const rows = (data.candy[target.account_id] || []).filter(row => row.account_id === target.account_id)
    result.value = runID.value
      ? rows.find(row => row.run_id === runID.value && row.group_id === target.group_id)
      : rows[rows.length - 1]
    running.value = active
    if (active) timer = setTimeout(refresh, 1800)
    else if (runID.value && !result.value) error.value = true
  } catch {
    error.value = true
  } finally {
    pending.value = false
  }
}

async function start() {
  if (pending.value || running.value || blocked.value || error.value) return
  pending.value = true
  runID.value = ''
  result.value = undefined
  try {
    const { data } = await apiClient.post<{ started: Task[] }>('/admin/codex-eval/start', {
      type: 'candy', targets: [target], model, effort, runs: 1
    })
    if (controller.signal.aborted) return
    const task = data.started[0]
    if (data.started.length !== 1 || !task?.id || task.target.account_id !== target.account_id || task.target.group_id !== target.group_id) {
      throw new Error('target')
    }
    runID.value = task.id
    running.value = true
    await refresh()
  } catch {
    error.value = true
    pending.value = false
  }
}

onMounted(refresh)
onUnmounted(() => {
  clearTimeout(timer)
  controller.abort()
})
</script>
