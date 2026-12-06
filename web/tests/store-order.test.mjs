import test from 'node:test'
import assert from 'node:assert/strict'
import { orderedStoreCards } from '../src/features/host-store/rules.ts'

const app = (name, sort_order, source_id = 'deploy') => ({
  name, sort_order, source_id, app_id: name.toLowerCase(), catalog_only: name === 'EasyHostAgent'
})

test('所有卡片按源数值升序，同值按名称，未配置的排在最后', () => {
  const entries = [
    app('EasyHostAgent', 20), app('EasyNetTopo', 15), app('C', 0), app('A', -1),
    app('B', 0), app('Z'), app('D', 10.5), app('EasyHostAgent', 10, 'other')
  ]
  assert.deepEqual(orderedStoreCards(entries).map(card => card.name),
    ['A', 'B', 'C', 'EasyHostAgent', 'D', 'EasyNetTopo', 'Z'])
})

test('旧源或空目录继续展示原生卡片，并与其他无序号条目按名称排列', () => {
  assert.deepEqual(orderedStoreCards([app('Z'), app('A')]).map(card => card.name), ['A', 'EasyHostAgent', 'Z'])
  assert.equal(orderedStoreCards([]).length, 1)
})
