// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// The lists of the designer come from the catalog of the skill: these tests
// check that they are taken as the designer needs them.

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const v = await import('../node_modules/.cache/servicegraph-test/validate.mjs')
const catalog = JSON.parse(readFileSync(new URL('../../skills/build-service-graph/assets/catalog.json', import.meta.url)))

test('every kind of the catalog has its known settings', () => {
  assert.deepEqual(Object.keys(v.SPEC_FIELDS.source).sort(), Object.keys(catalog.sources).sort())
  assert.deepEqual(Object.keys(v.SPEC_FIELDS.sink).sort(), Object.keys(catalog.sinks).sort())
  for (const kind of [...Object.keys(catalog.nodes), 'ensemble', 'foreach'])
    assert.ok(Array.isArray(v.SPEC_FIELDS.node[kind]), kind)
  // The older spellings the application still reads are known settings.
  assert.ok(v.SPEC_FIELDS.source.rtsp.includes('retry_backoff_ms'))
  assert.ok(v.SPEC_FIELDS.source.rtsp.includes('retry_backoff'))
  assert.ok(v.SPEC_FIELDS.node.websocket.includes('msgType'))
  assert.deepEqual(v.SPEC_FIELDS.sink.stdout, [])
})

test('the operations and values come from the catalog', () => {
  assert.deepEqual(v.MEDIA_OPS, catalog.nodes.media.operations.map((o) => o.name))
  assert.deepEqual(Object.keys(v.OPENAI_OPERATIONS), catalog.nodes.openai.operations.map((o) => o.name))
  assert.deepEqual(v.OPENAI_OPERATIONS.chat, { required: ['model', 'messages'], text: true, json: true, messages: 'messages', streams: true })
  assert.deepEqual(v.OPENAI_OPERATIONS.embeddings, { required: ['model', 'input'], text: false, json: false })
  assert.ok(v.HTTP_METHODS.includes('POST') && v.HTTP_METHODS.includes('TRACE'))
  assert.deepEqual(v.MERGE_MODES, ['concat', 'concat_template', 'expr'])
  assert.deepEqual(v.OVERFLOW_POLICIES.slice().sort(), ['block', 'drop_newest', 'drop_oldest'])
})

test('a setting the catalog does not list is reported, an older spelling is not', () => {
  const graph = (spec) => v.validateInput({ kind: 'rtsp', spec: { url: 'rtsp://camera/live', media_type: 'video', ...spec } })
  assert.equal(graph({ retry_backoff: 500 }).filter((e) => e.unknown).length, 0)
  assert.equal(graph({ frames: 3 }).filter((e) => e.unknown).length, 1)
  assert.ok(v.validateOutput({ kind: 'stdout', spec: { format: 'json' } }).some((e) => e.unknown === 'format'))
})
