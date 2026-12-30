<template>
  <div class="ocr-selector">
    <t-select :value="modelValue || 'vlm'" @change="handleChange">
      <t-option value="vlm" :label="t('ocrSettings.vlm')" />
      <t-option value="model" :label="t('ocrSettings.serviceOption')" />
      <t-option v-if="modelValue === 'paddleocr'" value="paddleocr" :label="t('ocrSettings.paddleocr')" />
      <t-option v-if="modelValue === 'http'" value="http" :label="t('ocrSettings.http')" />
    </t-select>
    <template v-if="modelValue === 'model'">
      <t-select :value="modelId || ''" :placeholder="t('ocrSettings.selectService')" filterable @change="handleModelChange">
        <t-option v-for="model in ocrModels" :key="model.id" :value="model.id" :label="model.display_name || model.name" />
      </t-select>
      <p class="ocr-help">{{ t('ocrSettings.serviceHint') }}</p>
    </template>
  </div>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ModelConfig } from '@/api/model'
const props = defineProps<{ modelValue?: string; modelId?: string; models: ModelConfig[] }>()
const emit = defineEmits<{ 'update:modelValue': [value: string]; 'update:modelId': [value: string] }>()
const { t } = useI18n()
const ocrModels = computed(() => props.models.filter(model => model.type === 'OCR' && (!model.status || model.status === 'active')))
function handleChange(value: unknown) {
  emit('update:modelValue', String(value))
  if (value !== 'model') emit('update:modelId', '')
}
function handleModelChange(value: unknown) { emit('update:modelId', String(value)) }
</script>
<style scoped>
.ocr-selector { display: flex; flex-direction: column; gap: 10px; width: 100%; }
.ocr-help { margin: 0; color: var(--td-text-color-secondary); font-size: 12px; line-height: 1.5; }
</style>
