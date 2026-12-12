<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { inspectPortRanges } from '../validation'

const props = defineProps<{ modelValue: string; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: string] }>()
type RangeRow = { id: number; start: string; end: string }
let nextId = 0
const rows = ref<RangeRow[]>([])
const serialize = () => rows.value.map(row => row.start && !row.end ? row.start : row.start + '-' + row.end).join(',')
const status = computed(() => inspectPortRanges(serialize()))

function load(value: string) {
  rows.value = value ? value.split(',').map(token => {
    const [start = '', end = ''] = token.split('-')
    return { id: ++nextId, start, end }
  }) : []
}
watch(() => props.modelValue, value => {
  if (value !== serialize()) load(value)
}, { immediate: true })

function changed() {
  emit('update:modelValue', serialize())
}
function add() {
  if (props.disabled || rows.value.length >= 100) return
  rows.value.push({ id: ++nextId, start: '', end: '' })
  changed()
}
function remove(id: number) {
  if (props.disabled) return
  rows.value = rows.value.filter(row => row.id !== id)
  changed()
}
</script>

<template>
  <div class="port-ranges-input">
    <div v-if="rows.length" class="range-head">
      <span>起始端口</span><span>结束端口（选填）</span><span></span>
    </div>
    <div v-for="row in rows" :key="row.id" class="range-row">
      <el-input v-model="row.start" type="number" :min="1" :max="65535" aria-label="起始端口"
        :disabled="disabled" placeholder="18000" @input="changed" />
      <el-input v-model="row.end" type="number" :min="1" :max="65535" aria-label="结束端口"
        :disabled="disabled" placeholder="18049" @input="changed" />
      <el-button :disabled="disabled" text type="danger" @click="remove(row.id)">删除</el-button>
    </div>
    <el-button plain size="small" :disabled="disabled || rows.length >= 100" @click="add">添加端口范围</el-button>
    <div v-if="status.error" class="range-error">{{ status.error }}</div>
    <div v-else class="range-hint">已配置 {{ status.count }} / 100 个端口，宿主机与容器端口 1:1 映射。留空不增加映射。</div>
  </div>
</template>

<style scoped>
.port-ranges-input { width: 100%; display: grid; gap: 8px; }
.range-head, .range-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto; align-items: center; gap: 8px; }
.range-head { color: var(--ent-muted); font-size: 12px; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 44px; }
.range-hint { color: var(--ent-muted); font-size: 12px; }
.range-error { color: var(--el-color-danger); font-size: 12px; }
.port-ranges-input > .el-button { justify-self: start; margin: 0; }
</style>
