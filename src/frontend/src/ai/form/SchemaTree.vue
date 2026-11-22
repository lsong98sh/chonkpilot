<template>
  <div class="st">
    <p v-if="!rows.length" class="st-empty">{{ t('aiForm.schemaEmpty') }}</p>
    <template v-for="row in rows" :key="row.key">
      <div v-if="row.kind === 'group'" class="st-group" :style="{ paddingLeft: `${row.depth * 12}px` }">
        <span class="st-group-label">{{ row.label }}</span>
        <code>{{ row.key }}</code>
      </div>

      <div v-else-if="row.kind === 'table'" class="st-table" :style="{ marginLeft: `${row.depth * 12}px` }">
        <div class="st-group">
          <span class="st-group-label">{{ row.label }}</span>
          <code>{{ row.key }}</code>
        </div>
        <table v-if="row.rows.length">
          <thead>
            <tr>
              <th v-for="column in row.columns" :key="column.key">{{ column.label }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(item, index) in row.rows" :key="index">
              <td v-for="column in row.columns" :key="column.key">{{ display(item?.[column.key]) }}</td>
            </tr>
          </tbody>
        </table>
        <p v-else class="st-hint">{{ t('aiForm.schemaEmptyTable') }}</p>
      </div>

      <div v-else class="st-row" :style="{ paddingLeft: `${row.depth * 12}px` }">
        <div class="st-head">
          <span class="st-label">{{ row.label }}</span>
          <em v-if="row.required" class="st-req">{{ t('aiForm.schemaRequired') }}</em>
          <span v-if="row.ai" class="st-ai">{{ t('aiForm.schemaAiSuggested') }}</span>
        </div>
        <div class="st-values">
          <span class="st-current" :title="row.currentText">{{ t('aiForm.schemaCurrent', { value: row.currentText }) }}</span>
          <span v-if="row.hasPending" class="st-pending" :title="row.pendingText">{{ t('aiForm.schemaPending', { value: row.pendingText }) }}</span>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup>
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { getPath, isPlainObject } from './descriptor'

const { t } = useI18n()

/**
 * 只读递归 schema 树（表单智能填写面板的「Schema」页签）。
 * 只展示当前值 / 待填值，**不生成 input/select/textarea**，不驱动实际表单。
 */
const props = defineProps({
  fields: { type: Array, default: () => [] },
  values: { type: Object, default: () => ({}) },
  pending: { type: Object, default: () => ({}) },
  aiSuggested: { type: Array, default: () => [] },
})

const rows = computed(() => {
  const output = []
  for (const field of props.fields || []) {
    appendField(output, field, 0)
  }
  return output
})

function appendField(output, field, depth) {
  const schema = parseSchema(field?.schema)
  if (schema?.type === 'object' && isPlainObject(schema.properties)) {
    output.push({ kind: 'group', key: field.key, label: field.label || field.key, depth })
    for (const [key, child] of Object.entries(schema.properties)) {
      appendField(output, childField(field, key, child, schema.required), depth + 1)
    }
    return
  }
  if (schema?.type === 'array' && schema.items?.type === 'object' && isPlainObject(schema.items.properties)) {
    const effective = pendingValue(field.key) !== undefined ? pendingValue(field.key) : getPath(props.values, field.key)
    const rows = Array.isArray(effective) ? effective : []
    const columns = Object.entries(schema.items.properties).map(([key, child]) => ({
      key,
      label: child?.title || key,
    }))
    output.push({ kind: 'table', key: field.key, label: field.label || field.key, depth, columns, rows })
    return
  }
  output.push(fieldRow(field, depth))
}

function fieldRow(field, depth) {
  const current = getPath(props.values, field.key)
  const pending = pendingValue(field.key)
  return {
    kind: 'field',
    key: field.key,
    label: field.label || field.key,
    depth,
    required: field.required === true,
    ai: props.aiSuggested.includes(field.key),
    hasPending: pending !== undefined,
    currentText: display(current),
    pendingText: display(pending),
  }
}

function childField(parent, key, schema, required) {
  return {
    key: `${parent.key}.${key}`,
    label: schema?.title || key,
    type: schema?.type || 'string',
    required: Array.isArray(required) ? required.includes(key) : false,
    schema,
  }
}

function pendingValue(key) {
  return getPath(props.pending, key)
}

function parseSchema(value) {
  if (!value) return null
  if (typeof value === 'object') return value
  try {
    return JSON.parse(value)
  } catch (_) {
    return null
  }
}

function display(value) {
  const dash = t('aiForm.schemaDash')
  if (value === undefined || value === null || value === '') return dash
  if (Array.isArray(value)) {
    if (!value.length) return dash
    if (value.every((item) => item == null || typeof item !== 'object')) return value.map(display).join(t('aiForm.listSeparator'))
    return JSON.stringify(value)
  }
  if (typeof value === 'object') {
    try {
      return JSON.stringify(value)
    } catch (_) {
      return String(value)
    }
  }
  return String(value)
}
</script>

<style scoped>
.st { display: flex; flex-direction: column; gap: 5px; padding: 8px; }
.st-empty { margin: 0; padding: 18px; color: var(--mute, #7a8798); font-size: 10px; text-align: center; }
.st-group { display: flex; align-items: baseline; gap: 7px; padding: 5px 6px 3px; color: var(--navy, #1f2d3d); font-size: 9px; font-weight: 700; }
.st-group-label { flex: 1; }
.st-group code { color: var(--mute, #7a8798); font-family: Consolas, monospace; font-size: 8px; font-weight: 400; }
.st-row { padding: 5px 7px; border: 1px solid var(--line, #e4e9f0); border-radius: 6px; background: #fbfcfe; }
.st-head { display: flex; align-items: center; gap: 5px; }
.st-label { flex: 1; color: var(--navy, #1f2d3d); font-size: 9px; font-weight: 600; }
.st-req { padding: 0 4px; border-radius: 5px; background: #fff3f0; color: #a33a3a; font-size: 7px; font-style: normal; }
.st-ai { padding: 0 4px; border-radius: 5px; background: #eef8f2; color: #257a45; font-size: 7px; }
.st-values { display: flex; flex-direction: column; gap: 1px; margin-top: 2px; }
.st-current, .st-pending { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 8px; }
.st-current { color: var(--mute, #7a8798); }
.st-pending { color: #257a45; }
.st-table { display: flex; flex-direction: column; gap: 4px; }
.st-table table { width: 100%; border-collapse: collapse; background: #fff; font-size: 8px; }
.st-table th, .st-table td { padding: 3px 5px; border: 1px solid var(--line, #e4e9f0); text-align: left; }
.st-table th { background: #f4f7fb; color: var(--navy, #1f2d3d); font-weight: 600; }
.st-hint { margin: 0; padding: 4px 6px; color: var(--mute, #7a8798); font-size: 8px; }
</style>