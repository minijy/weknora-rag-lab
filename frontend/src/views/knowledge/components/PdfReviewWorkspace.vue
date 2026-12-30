<script setup lang="ts">
import type { PdfViewport } from '@/utils/pdfViewport'
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ParseBlock, ParseIssue } from '@/api/knowledge-base/index'
import DocumentPreview from '@/components/document-preview.vue'
import { parseSourceLocators, validSourceBox, type SourceLocateRequest, type SourceLocator } from '@/utils/sourceLocator'

const props = defineProps<{
  knowledgeId: string
  knowledgeBaseId: string
  fileName: string
  fileType?: 'pdf' | 'docx'
  blocks: ParseBlock[]
}>()

const { t } = useI18n()
const page = ref<number | null | undefined>(null)
const issuesOnly = ref(false)
const selected = ref('')
const shown = ref(30)
const locate = ref<SourceLocateRequest | null>(null)
let token = 0
const word = computed(() => props.fileType === 'docx')
const wordLocationMissing = ref(false)
const syncEnabled = ref(true)
const layoutMode = ref(true)
const leftViewport = ref<PdfViewport | null>(null)
const rightViewport = ref<PdfViewport | null>(null)
const latestViewport: Partial<Record<'source' | 'blocks', PdfViewport>> = {}
function viewportChanged(side: 'source' | 'blocks', view: PdfViewport) {
  latestViewport[side] = view
  if (word.value || !layoutMode.value || !syncEnabled.value || activePane.value !== side) return
  if (page.value != null && page.value !== view.page) page.value = null
  const target = side === 'source' ? rightViewport : leftViewport
  target.value = { ...view, token: ++token }
}
const rightLocate = ref<SourceLocateRequest | null>(null)
function validDisplayRuns(block: ParseBlock) {
  const runs = block.attributes?.display_runs
  const length = Array.from(block.text || '').length
  if (!Array.isArray(runs)) return []
  return runs.filter(run => run && Number.isInteger(run.start) && Number.isInteger(run.end) && run.start >= 0 && run.end > run.start && run.end <= length && validSourceBox(run.bbox))
}
function validColumnWidths(block: ParseBlock) {
  const widths = block.attributes?.table_column_widths
  return Array.isArray(widths) && widths.length && widths.every(w => typeof w === 'number' && Number.isFinite(w) && w > 0) ? widths : []
}
function blockDisplayText(block: ParseBlock) {
  if (block.kind === 'image') {
    return typeof block.attributes?.ocr_text === 'string' ? block.attributes.ocr_text : ''
  }
  return block.text || ''
}
const regions = computed(() => filtered.value.flatMap(block => {
  const loc = block.locator
  if (!loc || !Number.isInteger(loc.page) || Number(loc.page) < 1) return []
  const parent = { id: block.id, page: Number(loc.page), bbox: validSourceBox(loc.bbox) ? loc.bbox as number[] : [], text: blockDisplayText(block), kind: block.kind, displayRuns: validDisplayRuns(block), columnWidths: validColumnWidths(block), label: `${block.kind} · ${blockDisplayText(block) || (block.kind === 'image' ? '暂无已保存的图片识别文字' : block.id)}`, warning: hasIssue(block) }
  const tokens = block.attributes?.ocr_regions
  if (block.kind !== 'image' || !Array.isArray(tokens) || !validSourceBox(loc.bbox)) return [parent]
  const [l,t,r,b] = loc.bbox as number[]
  const children = tokens.filter((x: any) => typeof x.text === 'string' && validSourceBox(x.bbox)).map((x: any) => {
    const bbox = [l! + x.bbox[0]*(r!-l!), t!+x.bbox[1]*(b!-t!), l!+x.bbox[2]*(r!-l!), t!+x.bbox[3]*(b!-t!)]
    return {...parent, id: `${block.id}::${x.id}`, text: x.text, kind: 'image_ocr_token',
      displayRuns: [{start:0,end:Array.from(x.text).length,bbox}], bbox,
      label: `${x.text} · OCR ${Math.round((x.score || 0)*100)}%`, warning: (x.score || 0) < .9}
  })
  return [{...parent, text: '', warning: true}, ...children]
}))
function chartText(block: ParseBlock, ids?: string[]) {
  const tokens = block.attributes?.ocr_regions
  if (!Array.isArray(tokens) || !ids?.length) return '未能确定'
  return ids.map(id => tokens.find((x: any) => x.id === id)?.text || '?').join(' / ')
}
const selectedBlock = computed(() => props.blocks.find(block => block.id === selected.value.split('::')[0]))
const unmappedBlocks = computed(() => filtered.value.filter(block => !validSourceBox(block.locator?.bbox)))
function rightPageChanged(value: number) {
  if (layoutMode.value || !syncEnabled.value || activePane.value !== 'blocks') return
  if (page.value != null && page.value !== value) page.value = null
  reveal({ type: 'pdf', page: value })
}
function selectRegion(id: string) {
  const block = props.blocks.find(block => block.id === id.split('::')[0])
  if (!block) return
  if (layoutMode.value && syncEnabled.value) {
    activePane.value = 'blocks'
    selected.value = id
    const view = latestViewport.blocks
    if (view) leftViewport.value = { ...view, token: ++token }
  } else selectBlock(block)
}
const blockPane = ref<HTMLElement | null>(null)
const activePane = ref<'source' | 'blocks'>('source')
let lastBlockLocation = ''
watch([syncEnabled, layoutMode], () => {
  const view = latestViewport[activePane.value]
  if (view) viewportChanged(activePane.value, view)
})
async function sourcePageChanged(value: number) {
  if (word.value || !syncEnabled.value || activePane.value !== 'source') return
  lastBlockLocation = ''
  if (page.value != null && page.value !== value) page.value = null
  if (layoutMode.value) return
  const index = filtered.value.findIndex(block => block.locator?.page === value)
  if (index < 0) return
  shown.value = Math.max(shown.value, index + 30)
  await nextTick()
  const panel = blockPane.value
  const target = panel?.querySelector<HTMLElement>(`[data-source-page="${value}"]`)
  if (panel && target) panel.scrollTop += target.getBoundingClientRect().top - panel.getBoundingClientRect().top - 8
}
function blocksScrolled() {
  if (word.value || layoutMode.value || !syncEnabled.value || activePane.value !== 'blocks') return
  const panel = blockPane.value
  if (!panel) return
  const top = panel.getBoundingClientRect().top + 20
  const items = [...panel.querySelectorAll<HTMLElement>('[data-source-page]')]
  const el = items.find(item => item.getBoundingClientRect().bottom > top)
  const block = filtered.value.find(item => item.id === el?.dataset.blockId)
  if (typeof block?.locator?.page === 'number' && block.locator.page > 0 && block.id !== lastBlockLocation) {
    lastBlockLocation = block.id
    reveal({ type: 'pdf', page: block.locator.page, bbox: validSourceBox(block.locator.bbox) ? block.locator.bbox : undefined })
  }
}


const pages = computed(() => [...new Set(props.blocks.flatMap(block => {
  const value = block.locator?.page
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? [value] : []
}))].sort((a, b) => a - b))
const pageOptions = computed(() => pages.value.map(value => ({
  label: t('knowledgeBase.pdfReviewPage', { page: value }),
  value,
})))
const hasIssue = (block: ParseBlock) => block.status !== 'completed' || !!block.issues?.length || block.attributes?.chart_review_status === 'needs_review'
const filtered = computed(() => props.blocks.filter(block =>
  word.value ? block.issues?.some(issue => issue.code === 'docx_unresolved_revision') :
    (page.value == null || block.locator?.page === page.value) &&
    (!issuesOnly.value || hasIssue(block)),
))
const moreWordChanges = computed(() => filtered.value.some(block => block.issues?.some(issue =>
  issue.code === 'docx_unresolved_revision' && issue.details?.more_revisions === true,
)))

function wordChange(issue: ParseIssue) {
  const details = issue.details
  if (!details || issue.code !== 'docx_unresolved_revision') return
  const kind = ['insertion', 'deletion', 'move_from', 'move_to'].find(value => value === details.kind)
  return {
    kind,
    part: typeof details.part === 'string' ? details.part : '',
    text: typeof details.text === 'string' ? details.text : '',
  }
}

function selectWordChange(block: ParseBlock, issue: ParseIssue) {
  const change = wordChange(issue)
  const [locator] = parseSourceLocators([block.locator])
  if (!change?.text || !locator?.block || (change.kind !== 'insertion' && change.kind !== 'deletion')) return
  selected.value = block.id
  wordLocationMissing.value = false
  locate.value = { locators: [locator], quotes: [change.text], trackedChange: change.kind, token: ++token }
}

function reveal(target: SourceLocator) {
  locate.value = { locators: [{ ...target, type: 'pdf' }], quotes: [], token: ++token }
}

function reviewCandidates(issue: ParseIssue) {
  const candidates = issue.details?.candidates
  if (!['pdf_local_ocr_colored_ink', 'pdf_vector_revision_marks', 'pdf_figure_ocr_candidates', 'pdf_raster_table_candidates'].includes(issue.code) || !Array.isArray(candidates)) return []
  return candidates.flatMap((item: unknown) => {
    if (!item || typeof item !== 'object' || !('text' in item) || !('bbox' in item)) return []
    return typeof item.text === 'string' && validSourceBox(item.bbox) ? [{ text: item.text, bbox: item.bbox }] : []
  })
}

function selectReviewCandidate(block: ParseBlock, bbox: NonNullable<SourceLocator['bbox']>) {
  const [locator] = parseSourceLocators([{ type: 'pdf', page: block.locator?.page, bbox, mapping: 'exact' }])
  if (locator) {
    selected.value = block.id
    reveal(locator)
  }
}

function selectBlock(block: ParseBlock) {
  activePane.value = 'blocks'
  selected.value = block.id
  const [locator] = parseSourceLocators([{ ...block.locator, type: 'pdf' }])
  if (locator) reveal(locator)
}

watch(() => props.knowledgeId, () => {
  activePane.value = 'source'
  lastBlockLocation = ''
  page.value = null
  issuesOnly.value = false
  selected.value = ''
  shown.value = 30
  locate.value = null
  rightLocate.value = null
  leftViewport.value = null
  rightViewport.value = null
  delete latestViewport.source
  delete latestViewport.blocks
})
watch(page, value => {
  selected.value = ''
  shown.value = 30
  if (value != null) {
    reveal({ type: 'pdf', page: value })
    rightLocate.value = { locators: [{ type: 'pdf', page: value }], quotes: [], token: ++token }
  }
})
watch(issuesOnly, () => {
  selected.value = ''
  shown.value = 30
})
</script>

<template>
  <div class="pdf-review-workspace" :data-testid="word ? 'docx-review-workspace' : 'pdf-review-workspace'">
    <div v-if="!word" class="pdf-review-filters" role="group" aria-label="PDF 对照设置">
        <t-checkbox v-model="layoutMode">原版面与坐标框</t-checkbox>
        <t-checkbox v-model="syncEnabled">同步滚动与缩放</t-checkbox>
        <t-select v-if="pageOptions.length" v-model="page" clearable :options="pageOptions"
          :placeholder="t('knowledgeBase.pdfReviewAllPages')" :aria-label="t('knowledgeBase.pdfReviewAllPages')" />
        <t-checkbox v-model="issuesOnly">{{ t('knowledgeBase.pdfReviewIssuesOnly') }}</t-checkbox>
      <t-tooltip content="仅按原件坐标排布实际识别文字，图片 OCR 按图片区域近似排布，未识别区域留空；字体为近似显示。点击框查看完整文字，橙框表示异常。">
        <span class="pdf-review-help" tabindex="0">使用说明 ⓘ</span>
      </t-tooltip>
    </div>

    <section @focusin="activePane = 'source'" @wheel.passive="activePane = 'source'" @pointerdown="activePane = 'source'" class="pdf-review-source" :aria-label="t(word ? 'knowledgeBase.docxReviewSource' : 'knowledgeBase.pdfReviewSource')">
      <h5 v-if="word">{{ t(word ? 'knowledgeBase.docxReviewSource' : 'knowledgeBase.pdfReviewSource') }}</h5>
      <DocumentPreview :knowledge-id="knowledgeId" :knowledge-base-id="knowledgeBaseId" :file-name="fileName"
        :file-type="fileType || 'pdf'" active source-mode fill-height :hide-toolbar="!word" :viewport="leftViewport" @viewport-change="viewportChanged('source', $event)" :locate="locate" :show-tracked-changes="word"
        @page-change="sourcePageChanged" @located="wordLocationMissing = word && !($event.found)" />
    </section>
    <section ref="blockPane" @scroll.passive="blocksScrolled" @focusin="activePane = 'blocks'" @wheel.passive="activePane = 'blocks'" @pointerdown="activePane = 'blocks'" :class="{ 'is-layout': !word && layoutMode }" class="pdf-review-blocks" :aria-label="t('knowledgeBase.pdfReviewBlocks')">
      <h5 v-if="word">{{ t(word ? 'knowledgeBase.docxReviewChanges' : 'knowledgeBase.pdfReviewBlocks') }}</h5>
      <p v-if="word && moreWordChanges" role="status">{{ t('knowledgeBase.docxReviewMoreChanges') }}</p>
      <p v-if="wordLocationMissing" role="status">{{ t('knowledgeBase.docxReviewLocationUnavailable') }}</p>
      <template v-if="!word && layoutMode">
        <DocumentPreview :knowledge-id="knowledgeId" :knowledge-base-id="knowledgeBaseId" :file-name="fileName"
          file-type="pdf" active source-mode fill-height hide-toolbar layout-text-only :viewport="rightViewport" @viewport-change="viewportChanged('blocks', $event)" :locate="rightLocate" :source-regions="regions" :selected-region="selected"
          @region-select="selectRegion" @page-change="rightPageChanged" />
      </template>
      <template v-else>
      <p v-if="!filtered.length" class="pdf-review-empty">{{ t('knowledgeBase.pdfReviewEmpty') }}</p>
      <article v-for="block in filtered.slice(0, shown)" :key="block.id" :data-source-page="block.locator?.page" :data-block-id="block.id" class="pdf-review-block"
        :class="{ 'is-selected': block.id === selected }">
        <button v-if="!word" type="button" class="pdf-review-block-heading" :aria-pressed="block.id === selected"
          @click="selectBlock(block)">
          <strong>{{ block.locator?.page ? t('knowledgeBase.pdfReviewPage', { page: block.locator.page }) :
            t('knowledgeBase.pdfReviewNoPage') }}</strong>
          <span>{{ block.kind }}</span>
          <t-tag size="small" variant="light" :theme="hasIssue(block) ? 'warning' : 'default'">{{ block.status }}</t-tag>
        </button>
        <small v-if="!word && block.route">{{ block.route }}</small>
        <div v-if="block.text" class="pdf-review-text">{{ block.text }}</div>
        <div v-for="issue in block.issues || []" :key="`${issue.code}-${issue.message}`">
          <template v-if="word">
            <template v-for="change in [wordChange(issue)]" :key="issue.code">
              <template v-if="change">
                <strong>{{ t(`knowledgeBase.docxReviewKind.${change.kind || 'unknown'}`) }}</strong>
                <p v-if="block.locator?.block">{{ t('knowledgeBase.docxReviewBlock', { block: block.locator.block }) }}</p>
                <small v-else>{{ change.part }}</small>
                <button v-if="block.locator?.block && change.text && (change.kind === 'insertion' || change.kind === 'deletion')"
                  type="button" class="pdf-review-block-heading pdf-review-ocr-candidate"
                  @click="selectWordChange(block, issue)">{{ change.text }}</button>
                <p v-else-if="change.text" class="pdf-review-text">{{ change.text }}</p>
              </template>
            </template>
          </template>
          <template v-else>
          <p class="pdf-review-issue">{{ issue.code === 'pdf_local_ocr_colored_ink' ?
            t('knowledgeBase.pdfReviewOcrColoredInk') : issue.code === 'pdf_vector_revision_marks' ?
            t('knowledgeBase.pdfReviewRevisionMarks') : issue.code === 'pdf_figure_ocr_candidates' ?
            t('knowledgeBase.pdfReviewFigureOcr') : issue.code === 'pdf_scan_sequence_gap' ?
            t('knowledgeBase.pdfReviewScanSequenceGap') : issue.message || issue.code }}</p>
          <button v-for="(candidate, index) in reviewCandidates(issue)" :key="index" type="button"
            class="pdf-review-block-heading pdf-review-ocr-candidate" @click="selectReviewCandidate(block, candidate.bbox)">
            {{ candidate.text }}
          </button>
          </template>
        </div>
      </article>
      <t-button v-if="filtered.length > shown" variant="outline" size="small" @click="shown += 30">
        {{ t('knowledgeBase.pdfReviewMore') }}
      </t-button>
      </template>
    </section>
        <div v-if="!word && layoutMode && selectedBlock" class="pdf-review-inspection" aria-live="polite">
          <strong>识别结果 · 第 {{ selectedBlock.locator?.page || '?' }} 页 · {{ selectedBlock.kind }}</strong>
          <p class="pdf-review-text">{{ blockDisplayText(selectedBlock) || '此区域没有已保存的识别文字' }}</p>
          <details v-if="Array.isArray(selectedBlock.attributes?.chart_relations) && selectedBlock.attributes.chart_relations.length">
            <summary>图表数据关联 · 待核对（不能作为已确认数据）</summary>
            <p v-for="row in selectedBlock.attributes.chart_relations" :key="row.value_id">
              数值：{{ chartText(selectedBlock, [row.value_id]) }}；年份候选：{{ chartText(selectedBlock, row.year_candidates) }}；
              类别候选：{{ chartText(selectedBlock, row.category_candidates) }}；指标候选：{{ chartText(selectedBlock, row.metric_candidates) }}。
              {{ row.reason }}
            </p>
          </details>
          <p v-for="issue in selectedBlock.issues || []" :key="issue.code">{{ issue.message || issue.code }}</p>
        </div>
        <details v-if="!word && layoutMode && unmappedBlocks.length" class="pdf-review-inspection">
          <summary>{{ unmappedBlocks.length }} 个块缺少解析坐标；可唯一匹配的文字按原件位置展示</summary>
          <p v-for="block in unmappedBlocks" :key="block.id">{{ block.text || block.id }}</p>
        </details>
  </div>
</template>

<style scoped>
.pdf-review-workspace {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  min-height: 440px;
}
.pdf-review-source, .pdf-review-blocks {
  min-width: 0;
  height: min(66vh, 680px);
  min-height: 360px;
  border: 1px solid var(--td-component-border);
  border-radius: 8px;
  overflow: auto;
}
.pdf-review-source { display: flex; flex-direction: column; overflow: hidden; }
.pdf-review-source :deep(.document-preview) { min-height: 0; flex: 1; }
.pdf-review-source h5, .pdf-review-blocks h5 { margin: 0; padding: 12px; font-size: 14px; }
.pdf-review-blocks.is-layout { display: flex; flex-direction: column; overflow: hidden; padding: 0; }
.pdf-review-blocks.is-layout h5 { padding: 12px; }
.pdf-review-blocks.is-layout > .document-preview { flex: 1; min-height: 160px; }
.pdf-review-inspection { grid-column: 1 / -1; max-height: 150px; overflow: auto; padding: 8px; border-top: 1px solid var(--td-component-border); font-size: 13px; }
.pdf-review-blocks { padding: 0 12px 12px; }
.pdf-review-blocks h5 { padding-inline: 0; }
.pdf-review-filters { grid-column: 1 / -1; display: flex; flex-wrap: wrap; align-items: center; gap: 10px 20px; padding: 8px 12px; border: 1px solid var(--td-component-border); border-radius: 8px; }
.pdf-review-filters :deep(.t-select__wrap) { width: 160px; max-width: 100%; }
.pdf-review-help { font-size: 12px; color: var(--td-text-color-secondary); cursor: help; }
.pdf-review-block { margin-bottom: 8px; padding: 8px; border: 1px solid var(--td-component-border); border-radius: 6px; }
.pdf-review-block.is-selected { border-color: var(--td-brand-color); }
.pdf-review-block-heading { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; width: 100%; padding: 0; border: 0; background: none; color: inherit; text-align: left; cursor: pointer; }
.pdf-review-ocr-candidate { margin-top: 6px; text-decoration: underline; text-align: start; overflow-wrap: anywhere; }
.pdf-review-text { margin-top: 6px; white-space: pre-wrap; overflow-wrap: anywhere; }
.pdf-review-issue { margin: 6px 0 0; color: var(--td-warning-color); }
.pdf-review-empty, small { color: var(--td-text-color-secondary); }
@media (max-width: 820px) { .pdf-review-workspace { grid-template-columns: minmax(0, 1fr); } }
</style>
