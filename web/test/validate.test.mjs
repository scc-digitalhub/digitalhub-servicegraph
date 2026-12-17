// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Tests of the graph validation of the designer (src/validate.js). The
// designer must refuse what the application refuses at start-up, and accept
// what it accepts: these cases pin the places where the two once disagreed.
//
// Run with `npm test`, which first bundles src/validate.js (its imports have
// no file extensions, as Vite allows) into node_modules/.cache.

import { test } from 'node:test'
import assert from 'node:assert/strict'

import { validateGraph, validateNode } from '../node_modules/.cache/servicegraph-test/validate.mjs'

const messages = (node, ctx) => validateNode(node, ctx).map(e => e.message)

const foreach = (spec) => ({ type: 'foreach', config: { spec: { items: 'body', ...spec } }, nodes: [] })
const ensemble = (spec) => ({ type: 'ensemble', config: { spec }, nodes: [] })
const queued = (overflow) => ({ type: 'sequence', queue: { size: 2, overflow }, nodes: [] })
const openinference = (spec) => ({
  type: 'service',
  config: { kind: 'openinference', spec: { address: 'model:8001', model_name: 'm', ...spec } },
})

// U1: the application compares on_error and the queue overflow exactly.
test('on_error is case-sensitive', () => {
  for (const node of [foreach({ on_error: 'Partial' }), ensemble({ merge_mode: 'concat', on_error: 'FAIL_FAST' })]) {
    assert.deepEqual(messages(node), ['On error must be one of: fail_fast, partial'])
  }
  for (const value of ['fail_fast', 'partial']) {
    assert.deepEqual(messages(foreach({ on_error: value })), [])
    assert.deepEqual(messages(ensemble({ merge_mode: 'concat', on_error: value })), [])
  }
})

test('queue overflow is case-sensitive', () => {
  assert.deepEqual(messages(queued('BLOCK')), ['Queue overflow must be one of: block, drop_oldest, drop_newest'])
  assert.deepEqual(messages(queued('Drop_Oldest')), ['Queue overflow must be one of: block, drop_oldest, drop_newest'])
  for (const value of ['block', 'drop_oldest', 'drop_newest']) {
    assert.deepEqual(messages(queued(value)), [])
  }
})

// U2: only a valid dropping policy makes a dropping queue.
test('a queue in a branch is dropping only with a dropping policy', () => {
  const inBranch = { insideBranch: true }
  assert.deepEqual(messages(queued('BLOCK'), inBranch), ['Queue overflow must be one of: block, drop_oldest, drop_newest'],
    'an invalid policy is reported once, and not as a dropping queue')
  assert.deepEqual(messages(queued('block'), inBranch), [])
  for (const value of ['drop_oldest', 'drop_newest']) {
    assert.deepEqual(messages(queued(value), inBranch),
      ['A queue inside an ensemble branch or a foreach cannot drop events: put it on the ensemble or foreach node'])
  }
})

// U3: the application lowercases merge_mode before every check.
test('merge_mode is case-insensitive in every check', () => {
  assert.deepEqual(messages(ensemble({ merge_mode: 'CONCAT_TEMPLATE' })), ['Template is required for concat_template mode'])
  assert.deepEqual(messages(ensemble({ merge_mode: 'Expr' })), ['Expression is required for expr mode'])
  assert.deepEqual(messages(ensemble({ merge_mode: 'EXPR', expr: 'results' })), [])
  assert.deepEqual(messages(ensemble({ merge_mode: 'CONCAT_TEMPLATE', template: '{{ . }}' })), [])
  assert.deepEqual(messages(ensemble({ merge_mode: 'Concat' })), [])
  assert.deepEqual(messages(ensemble({ merge_mode: 'merge' })), ['Merge mode must be one of: concat, concat_template, expr'])
})

// The application lowercases the OpenInference protocol: any case is valid.
test('protocol is case-insensitive', () => {
  for (const value of ['rest', 'REST', 'gRPC']) {
    assert.deepEqual(messages(openinference({ protocol: value })).filter(m => m.startsWith('Protocol')), [])
  }
  assert.deepEqual(messages(openinference({ protocol: 'http' })).filter(m => m.startsWith('Protocol')),
    ['Protocol must be one of: grpc, rest'])
})

// A queue that drops events leaves a caller waiting in a WebSocket graph that
// replies, whose flow carries a whole connection: refused there, as the
// application does. Allowed with an output, and in HTTP request/reply mode,
// where every request has a flow of its own.
test('a dropping queue is refused in a WebSocket graph that replies', () => {
  const graph = (overflow, output, kind = 'websocket') => ({
    input: { kind, spec: { port: 8080 } },
    flow: {
      type: 'service', name: 'slow', queue: { size: 2, overflow },
      config: { kind: 'transform', spec: { expr: 'body' } },
    },
    ...(output ? { output: { kind: 'stdout', spec: {} } } : {}),
  })
  const dropping = (g) => validateGraph(g).filter(e => e.message.includes('queue that drops events'))
  assert.equal(dropping(graph('drop_oldest', false)).length, 1)
  assert.equal(dropping(graph('drop_newest', false)).length, 1)
  assert.deepEqual(dropping(graph('block', false)), [])
  assert.deepEqual(dropping(graph('drop_oldest', true)), [])
  assert.deepEqual(dropping(graph('drop_oldest', false, 'http')), [])
})
