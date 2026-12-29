<template>
  <main class="evaluation-page" :aria-busy="loading || submitting">
    <header>
      <h1>{{ copy.title }}</h1>
      <button type="button" :disabled="loading" @click="reload">{{ copy.refresh }}</button>
    </header>

    <form v-if="auth.hasRole('admin')" class="evaluation-form" @submit.prevent="start">
      <label>{{ copy.dataset }} <input v-model.trim="datasetId" placeholder="default" /></label>
      <label>{{ copy.upload }} <input type="file" accept=".json,application/json" :disabled="submitting" @change="upload" /></label>
      <button type="submit" :disabled="submitting">{{ copy.start }}</button>
    </form>

    <p v-if="error" role="alert">{{ error }}</p>
    <p v-else-if="loading && !rows.length" role="status">{{ copy.loading }}</p>
    <p v-else-if="!rows.length" role="status">{{ copy.empty }}</p>
    <div v-if="rows.length" class="evaluation-results">
      <table>
        <thead><tr><th v-for="heading in copy.headers" :key="heading" scope="col">{{ heading }}</th></tr></thead>
        <tbody>
          <tr v-for="{ task, metric, quality } in rows" :key="task.id">
            <td>{{ task.dataset_id }}<br /><small>{{ new Date(task.start_time).toLocaleString(locale) }}</small></td>
            <td>{{ copy.status[task.status] ?? '—' }}<br v-if="task.err_msg" /><small v-if="task.err_msg">{{ task.err_msg }}</small></td>
            <td>{{ quality ? (quality.passed ? copy.passed : copy.failed) : '—' }}
              <ul v-if="quality?.issues?.length"><li v-for="issue in quality.issues" :key="issue">{{ issue }}</li></ul>
            </td>
            <td>{{ task.finished ?? 0 }} / {{ task.total ?? 0 }}</td>
            <td>{{ percent(metric?.retrieval_metrics?.precision) }}</td>
            <td>{{ percent(metric?.retrieval_metrics?.recall) }}</td>
            <td v-if="metric?.no_answer?.total">{{ metric.no_answer.passed }} / {{ metric.no_answer.total }}</td>
            <td v-else>—</td>
            <td>{{ percent(metric?.ragas_metrics?.faithfulness_samples ? metric.ragas_metrics.faithfulness : undefined) }}
              <small v-if="metric?.ragas_metrics?.faithfulness_samples">({{ metric.ragas_metrics.faithfulness_samples }})</small>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <nav v-if="offset > 0 || rows.length === pageSize" :aria-label="copy.pages">
      <button type="button" :disabled="loading || offset === 0" @click="changePage(-pageSize)">{{ copy.previous }}</button>
      <button type="button" :disabled="loading || rows.length < pageSize" @click="changePage(pageSize)">{{ copy.next }}</button>
    </nav>
  </main>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { get, post } from '@/utils/request'

interface EvaluationSummary {
  task: { id: string; dataset_id: string; start_time: string; status: number; finished?: number; total?: number; err_msg?: string }
  quality?: { passed: boolean; issues?: string[] }
  metric?: {
    retrieval_metrics?: { precision?: number; recall?: number }
    no_answer?: { total: number; judged: number; passed: number }
    ragas_metrics?: { faithfulness?: number; faithfulness_samples?: number }
  }
}

const auth = useAuthStore()
const { locale } = useI18n()
const copy = computed(() => locale.value.startsWith('zh') ? {
  title: 'RAG 评估', refresh: '刷新', dataset: '数据集 ID', start: '开始评估', loading: '正在加载评估记录…',
  empty: '暂无评估记录', readFailed: '无法加载评估记录', startFailed: '无法启动评估', upload: '导入 JSON 数据集', uploadFailed: '无法导入数据集，请检查 JSON 格式、段落编号和文件大小（最多 16 MB）',
  headers: ['数据集', '状态', '质量门槛', '进度', '召回精确率', '召回率', '无答案题通过数', '忠实度（评审题数）'],
  passed: '通过', failed: '未通过', status: ['排队中', '运行中', '已完成', '失败'], pages: '评估分页', previous: '上一页', next: '下一页',
} : {
  title: 'RAG evaluations', refresh: 'Refresh', dataset: 'Dataset ID', start: 'Run evaluation', loading: 'Loading evaluations…',
  empty: 'No evaluation runs yet', readFailed: 'Could not load evaluation runs', startFailed: 'Could not start evaluation', upload: 'Import JSON dataset', uploadFailed: 'Could not import dataset. Check the JSON format, passage IDs, and size (up to 16 MB).',
  headers: ['Dataset', 'Status', 'Release gate', 'Progress', 'Retrieval precision', 'Retrieval recall', 'No-answer passes', 'Faithfulness (judged questions)'],
  passed: 'Passed', failed: 'Failed', status: ['Queued', 'Running', 'Completed', 'Failed'], pages: 'Evaluation pages', previous: 'Previous', next: 'Next',
})

const pageSize = 25
const rows = ref<EvaluationSummary[]>([])
const datasetId = ref('')
const error = ref('')
const loading = ref(false)
const submitting = ref(false)
const offset = ref(0)
let generation = 0

function percent(value?: number) {
  return value === undefined ? '—' : new Intl.NumberFormat(locale.value, { style: 'percent', maximumFractionDigits: 1 }).format(value)
}
async function reload() {
  const current = ++generation
  loading.value = true
  error.value = ''
  try {
    const response = await get<{ data: EvaluationSummary[] }>('/api/v1/evaluation/history', { params: { limit: pageSize, offset: offset.value } })
    if (current === generation) rows.value = response.data
  } catch {
    if (current === generation) error.value = copy.value.readFailed
  } finally {
    if (current === generation) loading.value = false
  }
}
function changePage(delta: number) {
  offset.value += delta
  void reload()
}
async function upload(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  if (!file) return
  submitting.value = true
  error.value = ''
  const tenant = auth.selectedTenantId
  try {
    if (file.size > 16 * 1024 * 1024) throw new Error('Dataset is too large')
    const dataset = JSON.parse(await file.text())
    if (tenant !== auth.selectedTenantId) return
    const response = await post<{ data: { dataset_id: string } }>('/api/v1/evaluation/datasets', dataset)
    if (tenant === auth.selectedTenantId) datasetId.value = response.data.dataset_id
  } catch {
    if (tenant === auth.selectedTenantId) error.value = copy.value.uploadFailed
  } finally {
    input.value = ''
    submitting.value = false
  }
}
async function start() {
  submitting.value = true
  error.value = ''
  const tenant = auth.selectedTenantId
  try {
    await post('/api/v1/evaluation', { dataset_id: datasetId.value })
    if (tenant !== auth.selectedTenantId) return
    offset.value = 0
    await reload()
  } catch {
    if (tenant === auth.selectedTenantId) error.value = copy.value.startFailed
  } finally {
    submitting.value = false
  }
}
watch(() => auth.selectedTenantId, () => {
  offset.value = 0
  datasetId.value = ''
  rows.value = []
  void reload()
}, { immediate: true })
onUnmounted(() => { generation++ })
</script>

<style scoped>
.evaluation-page { padding: 24px; overflow: auto; height: 100%; }
header, .evaluation-form, nav { display: flex; align-items: center; gap: 12px; margin-bottom: 16px; }
header { justify-content: space-between; }
.evaluation-results { overflow-x: auto; }
table { width: 100%; border-collapse: collapse; text-align: left; }
th, td { padding: 12px; border-bottom: 1px solid var(--td-component-border); }
small { color: var(--td-text-color-secondary); }
nav { margin-top: 16px; }
</style>
