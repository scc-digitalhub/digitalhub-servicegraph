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
  assert.deepEqual(messages(queued('BLOCK')), ['Queue overflow must be one of: block, drop_newest, drop_oldest'])
  assert.deepEqual(messages(queued('Drop_Oldest')), ['Queue overflow must be one of: block, drop_newest, drop_oldest'])
  for (const value of ['block', 'drop_oldest', 'drop_newest']) {
    assert.deepEqual(messages(queued(value)), [])
  }
})

// U2: only a valid dropping policy makes a dropping queue.
test('a queue in a branch is dropping only with a dropping policy', () => {
  const inBranch = { insideBranch: true }
  assert.deepEqual(messages(queued('BLOCK'), inBranch), ['Queue overflow must be one of: block, drop_newest, drop_oldest'],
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

// The OpenAI node: the designer refuses what the application refuses at
// start-up (pkg/nodes/openaiclient/config.go), and accepts what it accepts.
const openai = (spec) => ({
  type: 'service',
  config: { kind: 'openai', spec: { base_url: 'http://model:8000/v1', model: 'm', ...spec } },
})
const ask = [{ role: 'user', content: [{ text: 'What is this?' }, { expr: 'body' }] }]

test('an openai node with messages, or with input_expr, is valid', () => {
  assert.deepEqual(messages(openai({ messages: ask, output: 'text' })), [])
  assert.deepEqual(messages(openai({ model: undefined, input_expr: 'body' })), [])
  assert.deepEqual(messages(openai({ base_url: '${OPENAI_BASE_URL:-http://localhost:11434/v1}', messages: ask })), [])
  assert.deepEqual(messages(openai({ operation: 'embeddings', param_exprs: { input: 'body.texts' } })), [])
  assert.deepEqual(messages(openai({ messages: [{ expr: 'body.history' }] })), [])
  assert.deepEqual(messages(openai({ messages: ask, stream: true })), [])
  assert.deepEqual(messages(openai({ operation: 'responses', messages: ask, output: 'json', max_tokens_per_minute: 10000 })), [])
  assert.deepEqual(messages(openai({ operation: 'embeddings', param_exprs: { input: 'body' }, output: 'tensor', tensor_name: 'input__0' })), [])
  assert.deepEqual(messages(openai({ operation: 'transcription', param_exprs: { file: 'body' }, output: 'text' })), [])
  assert.deepEqual(messages(openai({ operation: 'speech', params: { voice: 'alloy' }, param_exprs: { input: 'body' } })), [])
})

test('an openai node is refused as the application refuses it', () => {
  const cases = [
    [{ base_url: undefined, messages: ask }, 'Base URL is required'],
    [{ base_url: 'model:8000', messages: ask }, 'Base URL must be an http or https address'],
    [{ operation: 'assistants', messages: ask }, 'Operation must be one of: chat, completion, embeddings, image_generation, moderation, rerank, responses, speech, transcription, translation'],
    [{ operation: 'responses' }, 'Operation responses needs "input": set it in messages'],
    [{ operation: 'responses', messages: ask, params: { input: 'x' } }, '"input" is set both by messages and in params or param_exprs: set it in one'],
    [{ messages: ask, output: 'tensor' }, 'Only the embeddings operation gives a tensor'],
    [{ messages: ask, tensor_name: 'x' }, 'Tensor name is the name of the tensor of output tensor'],
    [{ messages: ask, max_tokens_per_minute: -1 }, 'Max tokens per minute must not be negative'],
    [{ operation: 'transcription' }, 'Operation transcription needs "file": set it in params or param_exprs'],
    [{ operation: 'transcription', param_exprs: { file: 'body' }, output: 'json' }, 'The answer of transcription is not written by a model: use output response or text'],
    [{ operation: 'speech', params: { input: 'hi' } }, 'Operation speech needs "voice": set it in params or param_exprs'],
    [{ operation: 'speech', params: { input: 'hi', voice: 'alloy' }, output: 'text' }, 'The answer of speech is not text: use output response'],
    [{}, 'Operation chat needs "messages": set it in messages'],
    [{ model: undefined, messages: ask }, 'Operation chat needs "model": set it in model'],
    [{ operation: 'embeddings' }, 'Operation embeddings needs "input": set it in params or param_exprs'],
    [{ messages: ask, params: { model: 'x' } }, '"model" is set both as model and in params or param_exprs: set it in one'],
    [{ messages: ask, params: { messages: [] } }, '"messages" is set both by messages and in params or param_exprs: set it in one'],
    [{ messages: ask, params: { stream: true } }, '"stream" cannot be set in params or param_exprs: use the stream setting of the node'],
    [{ messages: ask, params: { seed: 1 }, param_exprs: { seed: '1' } }, '"seed" is in both params and param_exprs: set it in one'],
    [{ operation: 'embeddings', params: { input: 'x' }, messages: ask }, 'Operation embeddings takes no messages'],
    [{ operation: 'embeddings', params: { input: 'x' }, output: 'text' }, 'The answer of embeddings is not text: use output response'],
    [{ messages: ask, output: 'yaml' }, 'Output must be one of: response, text, json, tensor'],
    [{ messages: ask, path: 'chat' }, 'Path must start with /'],
    [{ messages: [{ role: 'user' }] }, 'messages[0]: content is required'],
    [{ messages: [{ role: 'user', content: 'hi', name: 'x' }] }, 'messages[0]: unknown key "name": a message has role and content, or expr'],
    [{ messages: [{ role: 'user', content: [{ image: 'body' }] }] }, 'messages[0]: content[0]: unknown key "image": an entry has text or expr'],
    [{ operation: 'embeddings', params: { input: 'x' }, stream: true }, 'The answer of embeddings is not streamed: only chat and completion are'],
    [{ messages: ask, stream: 'yes' }, 'Stream must be true or false'],
  ]
  for (const [spec, message] of cases) {
    assert.ok(messages(openai(spec)).includes(message), `${JSON.stringify(spec)}: ${JSON.stringify(messages(openai(spec)))}`)
  }
})

test('a key written in the graph is a warning, not an error', () => {
  const graph = (apiKey) => ({
    input: { kind: 'http', spec: { port: 8080 } },
    flow: { ...openai({ messages: ask, api_key: apiKey }), name: 'ask' },
  })
  const warnings = (g) => validateGraph(g).filter(e => e.severity === 'warning').map(e => e.message)
  assert.deepEqual(validateGraph(graph('sk-literal')).filter(e => e.severity === 'error'), [])
  assert.equal(warnings(graph('sk-literal')).length, 1)
  assert.match(warnings(graph('sk-literal'))[0], /written in the graph/)
  assert.deepEqual(warnings(graph('${OPENAI_API_KEY}')), [])
  assert.deepEqual(warnings(graph(undefined)), [])
})
