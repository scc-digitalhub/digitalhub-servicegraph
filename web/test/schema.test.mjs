// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// The JSON Schema of a graph file (docs/site/schema/graph.schema.json) is
// generated from the catalog of the skill by scripts/graph-schema.mjs. These
// tests check that the file is what the catalog gives, and that it accepts
// every graph of the repository and refuses what the application refuses.

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import Ajv from 'ajv'
import yaml from 'js-yaml'
import { schemaText, catalogPath, schemaPath } from '../../scripts/graph-schema.mjs'

const root = fileURLToPath(new URL('../../', import.meta.url))
const schema = JSON.parse(readFileSync(schemaPath, 'utf8'))
const ajv = new Ajv({ allErrors: true })
const validate = ajv.compile(schema)
const errorsOf = (graph) => (validate(graph) ? [] : validate.errors.map((e) => `${e.dataPath} ${e.message}`))

test('the schema is what the catalog gives (run node scripts/graph-schema.mjs)', () => {
  assert.equal(readFileSync(schemaPath, 'utf8'), schemaText(JSON.parse(readFileSync(catalogPath, 'utf8'))))
})

function graphFiles(dir) {
  const out = []
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) out.push(...graphFiles(path))
    else if (/\.ya?ml$/.test(name)) out.push(path)
  }
  return out
}

test('every graph of the repository is valid against the schema', () => {
  const files = [
    ...graphFiles(join(root, 'examples')),
    ...readdirSync(join(root, 'test')).filter((n) => n.endsWith('.yaml')).map((n) => join(root, 'test', n)),
    ...graphFiles(join(root, 'test', 'eval', 'scenarios')).filter((f) => f.endsWith('pipeline.yaml')),
  ]
  let graphs = 0
  const problems = []
  for (const file of files) {
    let doc
    try { doc = yaml.load(readFileSync(file, 'utf8')) } catch { continue }
    // Files next to the graphs that are not graphs (compose files, Nuclio functions).
    if (!doc || typeof doc !== 'object' || !doc.input || !doc.flow) continue
    graphs++
    for (const e of errorsOf(doc)) problems.push(`${file.slice(root.length)}: ${e}`)
  }
  assert.ok(graphs > 30, `only ${graphs} graphs found`)
  assert.deepEqual(problems, [])
})

const base = (flow, extra = {}) => ({ input: { kind: 'http', spec: { port: 8080 } }, flow, ...extra })
const service = (kind, spec) => ({ type: 'service', name: 'n', config: { kind, spec } })

test('the schema refuses what the application refuses', () => {
  for (const [graph, why] of [
    [base(service('http', { url: 'http://x', retries: 3 })), 'an unknown setting'],
    [base(service('http', {})), 'a required setting left out'],
    [base(service('teleport', {})), 'an unknown kind'],
    [base(service('http', { url: 'http://x', timeout: 'soon' })), 'a setting of the wrong type'],
    [base(service('openinference', { address: 'a:1', model_name: 'm', input_tensor_spec: [{ datatype: 'FP32', shape: [1] }], protocol: 'udp' })), 'a value outside its closed set'],
    [base(service('media', { ops: [{ sharpen: {} }] })), 'an unknown media operation'],
    [base(service('media', { ops: [{ resize: { width: 2, depth: 3 } }] })), 'an unknown parameter of a media operation'],
    [base({ type: 'ring', nodes: [] }), 'an unknown node type'],
    [base(service('transform', { expr: 'body' }), { colour: 'red' }), 'an unknown top-level key'],
    [{ ...base(service('transform', { expr: 'body' })), output: { kind: 'stdout', spec: { format: 'json' } } }, 'a setting of a sink that has none'],
    [base({ type: 'ensemble', config: { spec: { merge_mode: 'sum' } }, nodes: [] }), 'a merge mode that does not exist'],
    [{ input: { kind: 'rtsp', spec: { url: 'rtsp://c', media_type: 'audio', retry_backoff: 500, retry_backoff_ms: 500 } }, output: { kind: 'stdout' }, flow: service('transform', { expr: 'body' }) }, 'a setting under both its names'],
    [base(service('websocket', { url: 'ws://x' })), 'a required setting under neither of its names'],
  ]) assert.notDeepEqual(errorsOf(graph), [], why)
})

test('the schema accepts what the application accepts', () => {
  for (const [graph, why] of [
    [base(service('http', { url: 'http://x', method: 'post', timeout: '${TIMEOUT:-30}' })), 'a method in lower case, a number as a placeholder'],
    [{ input: { kind: 'rtsp', spec: { url: 'rtsp://c', media_type: 'audio', retry_backoff: 500 } }, output: { kind: 'stdout' }, flow: service('transform', { expr: 'body' }) }, 'an older spelling'],
    [base(service('media', { ops: ['decode', { resize: { width: 224, height: 224 } }, { to_tensor: { name: 'x', dtype: 'fp32', layout: 'nchw' } }] })), 'operations, values in either case'],
    [base(service('openai', { base_url: 'http://x/v1', model: 'm', messages: [{ role: 'user', content: [{ text: 'hi' }, { expr: 'body' }] }, { expr: 'body.history' }] })), 'messages'],
    [base(service('websocket', { url: 'ws://x', msgType: 1 })), 'a required setting under its older name'],
    [base(service('openinference', { address: 'a:1', model_name: 'm', input_tensor_spec: [{ name: 'x', datatype: 'FP32', shape: [1, '${H}'] }] })), 'a placeholder in a list of numbers'],
    [base({ type: 'switch', nodes: [{ ...service('transform', { expr: 'body' }), when: 'body.ok' }, { ...service('transform', { expr: 'body' }), name: 'm' }] }), 'a switch'],
  ]) assert.deepEqual(errorsOf(graph), [], why)
})
