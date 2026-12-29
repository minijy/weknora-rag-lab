<script setup lang="ts">
import { computed, ref, watch } from 'vue'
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

const pages = computed(() => [...new Set(props.blocks.flatMap(block => {
  const value = block.locator?.page
  return typeof value === 'number' && Number.isInteger(value) && value > 0 ? [value] : []
}))].sort((a, b) => a - b))
const pageOptions = computed(() => pages.value.map(value => ({
  label: t('knowledgeBase.pdfReviewPage', { page: value }),
  value,
})))
const hasIssue = (block: ParseBlock) => block.status !== 'completed' || !!block.issues?.length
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
  selected.value = block.id
  const [locator] = parseSourceLocators([{ ...block.locator, type: 'pdf' }])
  if (locator) reveal(locator)
}

watch(() => props.knowledgeId, () => {
  page.value = null
  issuesOnly.value = false
  selected.value = ''
  shown.value = 30
  locate.value = null
})
watch(page, value => {
  selected.value = ''
  shown.value = 30
  if (value != null) reveal({ type: 'pdf', page: value })
})
watch(issuesOnly, () => {
  selected.value = ''
  shown.value = 30
})
</script>

<template>
  <div class="pdf-review-workspace" :data-testid="word ? 'docx-review-workspace' : 'pdf-review-workspace'">
    <section class="pdf-review-source" :aria-label="t(word ? 'knowledgeBase.docxReviewSource' : 'knowledgeBase.pdfReviewSource')">
      <h5>{{ t(word ? 'knowledgeBase.docxReviewSource' : 'knowledgeBase.pdfReviewSource') }}</h5>
      <DocumentPreview :knowledge-id="knowledgeId" :knowledge-base-id="knowledgeBaseId" :file-name="fileName"
        :file-type="fileType || 'pdf'" active source-mode fill-height :locate="locate" :show-tracked-changes="word"
        @located="wordLocationMissing = word && !($event.found)" />
    </section>
    <section class="pdf-review-blocks" :aria-label="t('knowledgeBase.pdfReviewBlocks')">
      <h5>{{ t(word ? 'knowledgeBase.docxReviewChanges' : 'knowledgeBase.pdfReviewBlocks') }}</h5>
      <p v-if="word && moreWordChanges" role="status">{{ t('knowledgeBase.docxReviewMoreChanges') }}</p>
      <p v-if="wordLocationMissing" role="status">{{ t('knowledgeBase.docxReviewLocationUnavailable') }}</p>
      <div v-if="!word" class="pdf-review-filters">
        <t-select v-if="pageOptions.length" v-model="page" clearable :options="pageOptions"
          :placeholder="t('knowledgeBase.pdfReviewAllPages')" :aria-label="t('knowledgeBase.pdfReviewAllPages')" />
        <t-checkbox v-model="issuesOnly">{{ t('knowledgeBase.pdfReviewIssuesOnly') }}</t-checkbox>
      </div>
      <p v-if="!filtered.length" class="pdf-review-empty">{{ t('knowledgeBase.pdfReviewEmpty') }}</p>
      <article v-for="block in filtered.slice(0, shown)" :key="block.id" class="pdf-review-block"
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
    </section>
  </div>
</template>

<style scoped>
.pdf-review-workspace {
  display: grid;
  grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr);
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
.pdf-review-blocks { padding: 0 12px 12px; }
.pdf-review-blocks h5 { padding-inline: 0; }
.pdf-review-filters { display: grid; gap: 8px; margin-bottom: 12px; }
.pdf-review-block { margin-bottom: 8px; padding: 8px; border: 1px solid var(--td-component-border); border-radius: 6px; }
.pdf-review-block.is-selected { border-color: var(--td-brand-color); }
.pdf-review-block-heading { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; width: 100%; padding: 0; border: 0; background: none; color: inherit; text-align: left; cursor: pointer; }
.pdf-review-ocr-candidate { margin-top: 6px; text-decoration: underline; text-align: start; overflow-wrap: anywhere; }
.pdf-review-text { margin-top: 6px; white-space: pre-wrap; overflow-wrap: anywhere; }
.pdf-review-issue { margin: 6px 0 0; color: var(--td-warning-color); }
.pdf-review-empty, small { color: var(--td-text-color-secondary); }
@media (max-width: 820px) { .pdf-review-workspace { grid-template-columns: minmax(0, 1fr); } }
</style>
