// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// validate.js — field-level and graph-level validation helpers.
//
// The rules mirror those the application applies at start-up (see
// `servicegraph --validate`), so that a graph the designer accepts is one the
// application accepts. Expressions, templates and JSONPath conditions are only
// checked for presence: they are compiled by the application.
//
// Field validators return { field: string, message: string }[].
// validateGraph returns { path: string, message: string, severity }[], where
// severity is 'error' or 'warning'.

import {
  NODE_KINDS, SOURCE_KINDS, SINK_KINDS, NODE_TYPES, CONTAINER_TYPES, STREAM_ONLY_SOURCES,
} from './store/graphStore'

export const HTTP_METHODS   = ['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS']
export const MERGE_MODES    = ['concat', 'concat_template', 'expr']
export const ERROR_POLICIES = ['fail_fast', 'partial']
export const OVERFLOW_POLICIES = ['block', 'drop_oldest', 'drop_newest']
// The operations of the OpenAI node: the fields a request must have, whether
// the answer has text (output: text), whether that text is written by a model
// and may hold JSON (output: json), and whether it takes messages.
export const OPENAI_OPERATIONS = {
  chat:             { required: ['model', 'messages'], text: true, json: true, messages: 'messages', streams: true },
  responses:        { required: ['model', 'input'], text: true, json: true, messages: 'input' },
  completion:       { required: ['model', 'prompt'], text: true, json: true, streams: true },
  embeddings:       { required: ['model', 'input'] },
  moderation:       { required: ['input'] },
  rerank:           { required: ['model', 'query', 'documents'] },
  image_generation: { required: ['prompt'] },
  transcription:    { required: ['model', 'file'], text: true },
  translation:      { required: ['model', 'file'], text: true },
  speech:           { required: ['model', 'input', 'voice'] },
}
export const OPENAI_OUTPUTS = ['response', 'text', 'json', 'tensor']
export const MEDIA_OPS = [
  'decode', 'encode', 'crop', 'resize', 'color', 'blur', 'pixelate', 'draw_boxes',
  'to_tensor', 'from_tensor',
  'resample', 'pcm', 'pad_or_trim', 'vad', 'wav',
]

// ── Known settings ──────────────────────────────────────────────────────────
// The settings of each kind, as the Go configuration types declare them. The
// application rejects any other key (strict decoding, case-insensitive).
const SPEC_FIELDS = {
  source: {
    http:      ['host', 'port', 'read_timeout', 'write_timeout', 'process_timeout', 'max_input_size', 'response_headers'],
    websocket: ['host', 'port', 'capacity', 'max_message_size'],
    mjpeg:     ['url', 'frame_interval', 'read_timeout', 'max_retries', 'retry_backoff_ms'],
    rtsp:      ['url', 'media_type', 'frame_interval', 'jpeg_quality', 'audio_max_size',
                'audio_processing_interval', 'audio_chunk_size', 'max_retries', 'retry_backoff_ms',
                'retry_backoff'],  // its older name, still read
  },
  sink: {
    file:      ['file_name'],
    folder:    ['folder_path', 'filename_pattern'],
    webhook:   ['url', 'params', 'headers', 'parallelism', 'forward_headers', 'timeout',
                'max_retries', 'retry_on', 'retry_backoff_ms'],
    websocket: ['url', 'msg_type', 'params', 'headers', 'max_retries', 'retry_backoff_ms'],
    mjpeg:     ['host', 'port', 'path'],
    // No settings: any key is refused.
    stdout:    [],
    ignore:    [],
    errorlog:  [],
  },
  node: {
    http:          ['url', 'method', 'params', 'headers', 'num_instances', 'input_template', 'output_template',
                    'input_expr', 'output_expr', 'forward_headers', 'forward_params', 'timeout',
                    'circuit_breaker', 'retry_on', 'max_retries', 'retry_backoff_ms'],
    websocket:     ['url', 'msg_type', 'params', 'headers', 'input_template', 'output_template',
                    'input_expr', 'output_expr', 'max_retries', 'retry_backoff_ms'],
    openinference: ['address', 'model_name', 'model_version', 'params', 'num_instances',
                    'input_tensor_spec', 'output_tensor_spec', 'timeout', 'protocol', 'max_retries',
                    'retry_backoff_ms', 'circuit_breaker', 'input_templates', 'output_template',
                    'input_exprs', 'output_expr'],
    openai:        ['base_url', 'operation', 'path', 'api_key', 'model', 'params', 'param_exprs', 'messages',
                    'input_expr', 'image_detail', 'max_media_items', 'stream', 'output', 'tensor_name', 'output_expr', 'output_part',
                    'max_tokens_per_minute',
                    'headers', 'query', 'forward_headers', 'num_instances', 'timeout', 'max_retries',
                    'retry_on', 'retry_backoff_ms', 'circuit_breaker'],
    transform:     ['expr', 'headers', 'parts', 'num_instances'],
    media:         ['input', 'ops', 'output_part', 'num_instances'],
    ensemble:      ['merge_mode', 'template', 'expr', 'on_error', 'join_timeout_ms', 'max_pending'],
    foreach:       ['items', 'on_error', 'max_items'],
  },
}

/** Reports the keys of spec that the kind does not have. */
function checkKnownFields(errors, spec, known, what, removable = true) {
  if (!known || !spec || typeof spec !== 'object') return
  const lower = known.map(k => k.toLowerCase())
  Object.keys(spec).forEach((key) => {
    // The WebSocket node also accepts the historical spelling msgType.
    const k = key.toLowerCase() === 'msgtype' ? 'msg_type' : key.toLowerCase()
    if (!lower.includes(k))
      errors.push({ field: key, message: `Unknown setting "${key}" for ${what}`, ...(removable ? { unknown: key } : {}) })
  })
}

// ── Helpers ─────────────────────────────────────────────────────────────────

const isSet = (v) => v !== undefined && v !== null && v !== ''
const isBlank = (v) => typeof v !== 'string' || v.trim() === ''

// A ${VAR} placeholder is expanded from the environment when the application
// reads the graph: its value cannot be checked here.
export const isPlaceholder = (v) => typeof v === 'string' && v.includes('${')

/** Checks that spec[field], when set, is an integer within [min, max]. */
function checkInt(errors, spec, field, { min, max, label } = {}) {
  const v = spec?.[field]
  if (!isSet(v) || isPlaceholder(v)) return
  const name = label || field
  if (typeof v !== 'number' || !Number.isInteger(v)) {
    errors.push({ field, message: `${name} must be a whole number` })
    return
  }
  if (min !== undefined && v < min) {
    errors.push({ field, message: min === 0 ? `${name} must not be negative` : `${name} must be at least ${min}` })
  } else if (max !== undefined && v > max) {
    errors.push({ field, message: `${name} must be at most ${max}` })
  }
}

function checkRequired(errors, spec, field, label) {
  const v = spec?.[field]
  if (isPlaceholder(v)) return
  if (isBlank(v)) errors.push({ field, message: `${label} is required` })
}

// checkOneOf checks a value against its allowed values. The comparison is
// exact, as it is in Go, unless ignoreCase says the application lowercases
// the value first (as it does for the OpenInference protocol).
function checkOneOf(errors, spec, field, allowed, label, { ignoreCase = false } = {}) {
  const v = spec?.[field]
  if (!isSet(v) || isPlaceholder(v)) return
  const value = ignoreCase && typeof v === 'string' ? v.toLowerCase() : v
  if (!allowed.includes(value))
    errors.push({ field, message: `${label || field} must be one of: ${allowed.join(', ')}` })
}

function checkStatusList(errors, spec, field) {
  const v = spec?.[field]
  if (v === undefined) return
  if (!Array.isArray(v) || v.some(c => !Number.isInteger(c) || c < 100 || c > 599))
    errors.push({ field, message: `${field} must be a list of HTTP status codes` })
}

function checkStringList(errors, spec, field) {
  const v = spec?.[field]
  if (v === undefined) return
  if (!Array.isArray(v) || v.some(s => typeof s !== 'string'))
    errors.push({ field, message: `${field} must be a list of names` })
}

function checkBreaker(errors, spec) {
  const cb = spec?.circuit_breaker
  if (cb === undefined || cb === null) return
  if (typeof cb !== 'object') {
    errors.push({ field: 'circuit_breaker', message: 'circuit_breaker must be a map' })
    return
  }
  checkKnownFields(errors, cb, ['failure_threshold', 'reset_timeout'], 'the circuit breaker', false)
  if (!Number.isInteger(cb.failure_threshold) || cb.failure_threshold < 1)
    errors.push({ field: 'circuit_breaker', message: 'Circuit breaker failure threshold must be at least 1' })
  checkInt(errors, cb, 'reset_timeout', { min: 0, label: 'Circuit breaker reset timeout' })
}

function checkTemplateXorExpr(errors, spec, direction) {
  if (isSet(spec?.[`${direction}_template`]) && isSet(spec?.[`${direction}_expr`]))
    errors.push({
      field: `${direction}_expr`,
      message: `Set either ${direction}_template or ${direction}_expr, not both`,
    })
}

// ── Input (source) ──────────────────────────────────────────────────────────
export function validateInput(data) {
  const errors = []
  if (!data) return errors
  const spec = data.spec || {}
  if (!SOURCE_KINDS.includes(data.kind)) {
    errors.push({ field: 'kind', message: `Unknown source kind "${data.kind}"` })
    return errors
  }
  checkKnownFields(errors, spec, SPEC_FIELDS.source[data.kind], `a ${data.kind} source`)
  if (data.kind === 'http') {
    checkInt(errors, spec, 'port', { min: 0, max: 65535, label: 'Port' })
    checkInt(errors, spec, 'read_timeout', { min: 0, label: 'Read timeout' })
    checkInt(errors, spec, 'write_timeout', { min: 0, label: 'Write timeout' })
    checkInt(errors, spec, 'process_timeout', { min: 0, label: 'Process timeout' })
    checkInt(errors, spec, 'max_input_size', { min: 0, label: 'Max input size' })
    checkStringList(errors, spec, 'response_headers')
  }
  if (data.kind === 'websocket') {
    checkInt(errors, spec, 'port', { min: 0, max: 65535, label: 'Port' })
    checkInt(errors, spec, 'capacity', { min: 1, label: 'Capacity' })
    checkInt(errors, spec, 'max_message_size', { min: 0, label: 'Max message size' })
  }
  if (data.kind === 'mjpeg') {
    checkRequired(errors, spec, 'url', 'URL')
    checkInt(errors, spec, 'frame_interval', { min: 1, label: 'Frame interval' })
    checkInt(errors, spec, 'read_timeout', { min: 0, label: 'Read timeout' })
    checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
    checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  }
  if (data.kind === 'rtsp') {
    checkRequired(errors, spec, 'url', 'URL')
    if (!['video', 'audio'].includes(spec.media_type))
      errors.push({ field: 'media_type', message: 'Media type must be "video" or "audio"' })
    checkInt(errors, spec, 'frame_interval', { min: 0, label: 'Frame interval' })
    checkInt(errors, spec, 'jpeg_quality', { min: 0, max: 100, label: 'JPEG quality' })  // 0: the default
    checkInt(errors, spec, 'audio_max_size', { min: 0, label: 'Audio max size' })
    checkInt(errors, spec, 'audio_processing_interval', { min: 0, label: 'Audio processing interval' })
    checkInt(errors, spec, 'audio_chunk_size', { min: 0, label: 'Audio chunk size' })
    checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
    checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
    checkInt(errors, spec, 'retry_backoff', { min: 0, label: 'Retry backoff' })
    if (spec.retry_backoff_ms !== undefined && spec.retry_backoff !== undefined)
      errors.push({ field: 'retry_backoff', message: 'Set retry_backoff_ms only: retry_backoff is its older name' })
    const maxSize = Number.isInteger(spec.audio_max_size) && spec.audio_max_size > 0 ? spec.audio_max_size : 1048576
    if (Number.isInteger(spec.audio_chunk_size) && spec.audio_chunk_size > maxSize)
      errors.push({ field: 'audio_chunk_size', message: `Audio chunk size must not exceed the audio max size (${maxSize})` })
  }
  return errors
}

// ── Output (sink) ───────────────────────────────────────────────────────────
export function validateOutput(data) {
  const errors = []
  if (!data) return errors
  const spec = data.spec || {}
  if (![...SINK_KINDS, 'errorlog'].includes(data.kind)) {
    errors.push({ field: 'kind', message: `Unknown sink kind "${data.kind}"` })
    return errors
  }
  checkKnownFields(errors, spec, SPEC_FIELDS.sink[data.kind], `a ${data.kind} sink`)
  if (data.kind === 'file') checkRequired(errors, spec, 'file_name', 'File name')
  if (data.kind === 'folder') {
    checkRequired(errors, spec, 'folder_path', 'Folder path')
    checkRequired(errors, spec, 'filename_pattern', 'Filename pattern')
  }
  if (data.kind === 'webhook') {
    checkRequired(errors, spec, 'url', 'URL')
    checkInt(errors, spec, 'parallelism', { min: 0, label: 'Parallelism' })
    checkInt(errors, spec, 'timeout', { min: 0, label: 'Timeout' })
    checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
    checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
    checkStatusList(errors, spec, 'retry_on')
    checkStringList(errors, spec, 'forward_headers')
  }
  if (data.kind === 'websocket') {
    checkRequired(errors, spec, 'url', 'URL')
    checkOneOf(errors, spec, 'msg_type', [1, 2], 'Message type')
    checkInt(errors, spec, 'max_retries', { min: -1, label: 'Max retries' })
    checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  }
  if (data.kind === 'mjpeg') {
    checkInt(errors, spec, 'port', { min: 0, max: 65535, label: 'Port' })
    if (isSet(spec.path) && !isPlaceholder(spec.path) && !String(spec.path).startsWith('/'))
      errors.push({ field: 'path', message: 'Path must begin with /' })
  }
  return errors
}

// ── Service nodes ───────────────────────────────────────────────────────────
function validateHTTPNode(spec, errors) {
  checkRequired(errors, spec, 'url', 'URL')
  if (isSet(spec.method) && !isPlaceholder(spec.method) &&
      !['CONNECT', 'TRACE', ...HTTP_METHODS].includes(String(spec.method).toUpperCase()))
    errors.push({ field: 'method', message: `Unsupported HTTP method "${spec.method}"` })
  checkInt(errors, spec, 'num_instances', { min: 0, label: 'Num instances' })
  checkInt(errors, spec, 'timeout', { min: 0, label: 'Timeout' })
  checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
  checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  checkStatusList(errors, spec, 'retry_on')
  checkStringList(errors, spec, 'forward_headers')
  checkStringList(errors, spec, 'forward_params')
  checkBreaker(errors, spec)
  checkTemplateXorExpr(errors, spec, 'input')
  checkTemplateXorExpr(errors, spec, 'output')
}

function validateWSNode(spec, errors) {
  checkRequired(errors, spec, 'url', 'URL')
  // Unlike the WebSocket sink, the node has no default message type.
  if (!isPlaceholder(spec.msg_type) && ![1, 2].includes(spec.msg_type))
    errors.push({ field: 'msg_type', message: 'Message type is required: 1 (text) or 2 (binary)' })
  checkInt(errors, spec, 'max_retries', { min: -1, label: 'Max retries' })
  checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  checkTemplateXorExpr(errors, spec, 'input')
  checkTemplateXorExpr(errors, spec, 'output')
}

function validateTensors(errors, spec, field, label, { nonEmpty, required = true }) {
  const tensors = spec[field]
  if (tensors === undefined || tensors === null) {
    if (required) errors.push({ field, message: `${label} are required` })
    return
  }
  if (!Array.isArray(tensors)) {
    errors.push({ field, message: `${label} must be a list` })
    return
  }
  if (nonEmpty && tensors.length === 0) errors.push({ field, message: `At least one ${label.toLowerCase().replace(/s$/, '')} is required` })
  tensors.forEach((t, i) => {
    if (isBlank(t?.datatype)) errors.push({ field, message: `${label} #${i + 1}: data type is required` })
    if (!Array.isArray(t?.shape) || t.shape.length === 0) errors.push({ field, message: `${label} #${i + 1}: shape is required` })
  })
}

function validateOINode(spec, errors) {
  checkRequired(errors, spec, 'address', 'Address')
  checkRequired(errors, spec, 'model_name', 'Model name')
  checkOneOf(errors, spec, 'protocol', ['grpc', 'rest'], 'Protocol', { ignoreCase: true })
  checkInt(errors, spec, 'num_instances', { min: 0, label: 'Num instances' })
  checkInt(errors, spec, 'timeout', { min: 0, label: 'Timeout' })
  checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
  checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  checkBreaker(errors, spec)
  validateTensors(errors, spec, 'input_tensor_spec', 'Input tensors', { nonEmpty: true })
  // Optional, and not used by the node: every output of the response is returned.
  validateTensors(errors, spec, 'output_tensor_spec', 'Output tensors', { nonEmpty: false, required: false })

  const params = spec.params
  if (params && typeof params === 'object') {
    Object.entries(params).forEach(([k, v]) => {
      if (v !== null && typeof v === 'object')
        errors.push({ field: 'params', message: `Parameter "${k}" must be a string, a boolean or a number` })
    })
  }

  const inputNames = (Array.isArray(spec.input_tensor_spec) ? spec.input_tensor_spec : []).map(t => t?.name)
  const templates = Array.isArray(spec.input_templates) ? spec.input_templates : []
  templates.forEach((t, i) => {
    if (isBlank(t?.name)) errors.push({ field: 'input_templates', message: `Input template #${i + 1}: tensor name is required` })
    if (isBlank(t?.template)) errors.push({ field: 'input_templates', message: `Input template #${i + 1}: template is required` })
  })
  const seen = new Set()
  ;(Array.isArray(spec.input_exprs) ? spec.input_exprs : []).forEach((e, i) => {
    const label = `Input expression #${i + 1}`
    if (isBlank(e?.name)) errors.push({ field: 'input_exprs', message: `${label}: tensor name is required` })
    else if (!inputNames.includes(e.name)) errors.push({ field: 'input_exprs', message: `${label}: "${e.name}" is not an input tensor` })
    else if (seen.has(e.name)) errors.push({ field: 'input_exprs', message: `Input tensor "${e.name}" has more than one expression` })
    else if (templates.some(t => t?.name === e.name)) errors.push({ field: 'input_exprs', message: `Input tensor "${e.name}" has both a template and an expression: set one` })
    if (isBlank(e?.expr)) errors.push({ field: 'input_exprs', message: `${label}: expression is required` })
    if (e?.name) seen.add(e.name)
  })
  if (isSet(spec.output_template) && isSet(spec.output_expr))
    errors.push({ field: 'output_expr', message: 'Set either output_template or output_expr, not both' })
}

const isMap = (v) => v !== null && typeof v === 'object' && !Array.isArray(v)

/** The problem with one entry of the messages of an OpenAI node, or null. */
function openAIMessageProblem(entry) {
  if (!isMap(entry)) return 'a message is a map: role and content, or expr'
  if ('expr' in entry) {
    if (Object.keys(entry).length !== 1) return 'a message given by expr has no other key'
    return isBlank(entry.expr) ? 'expr must be an expression' : null
  }
  const unknown = Object.keys(entry).find(k => k !== 'role' && k !== 'content')
  if (unknown) return `unknown key "${unknown}": a message has role and content, or expr`
  if (isBlank(entry.role)) return 'role is required'
  const { content } = entry
  if (typeof content === 'string') return null
  if (content === undefined || content === null) return 'content is required'
  if (!Array.isArray(content)) return 'content is a string or a list of entries with text or expr'
  if (content.length === 0) return 'content is empty'
  for (let i = 0; i < content.length; i++) {
    const part = content[i]
    if (!isMap(part) || Object.keys(part).length !== 1) return `content[${i}]: an entry is a map with one key: text or expr`
    const [key] = Object.keys(part)
    if (key !== 'text' && key !== 'expr') return `content[${i}]: unknown key "${key}": an entry has text or expr`
    if (typeof part[key] !== 'string') return `content[${i}]: ${key} must be a string`
  }
  return null
}

/** Whether an API key is written in the graph, rather than taken from the environment. */
export const isLiteralKey = (v) => typeof v === 'string' && v.trim() !== '' && !isPlaceholder(v)

function validateOpenAINode(spec, errors) {
  checkRequired(errors, spec, 'base_url', 'Base URL')
  if (isSet(spec.base_url) && !isPlaceholder(spec.base_url) && !/^https?:\/\/[^/]/.test(spec.base_url))
    errors.push({ field: 'base_url', message: 'Base URL must be an http or https address' })
  const operationName = spec.operation ?? 'chat'
  const operation = OPENAI_OPERATIONS[operationName]
  if (!operation)
    errors.push({ field: 'operation', message: `Operation must be one of: ${Object.keys(OPENAI_OPERATIONS).join(', ')}` })
  if (isSet(spec.path) && !String(spec.path).startsWith('/'))
    errors.push({ field: 'path', message: 'Path must start with /' })
  checkOneOf(errors, spec, 'output', OPENAI_OUTPUTS, 'Output')
  if (operation && !operation.text && ['text', 'json'].includes(spec.output) && spec.output !== 'tensor')
    errors.push({ field: 'output', message: `The answer of ${operationName} is not text: use output response` })
  else if (operation && !operation.json && spec.output === 'json')
    errors.push({ field: 'output', message: `The answer of ${operationName} is not written by a model: use output response or text` })
  if (spec.output === 'tensor' && operationName !== 'embeddings')
    errors.push({ field: 'output', message: 'Only the embeddings operation gives a tensor' })
  if (isSet(spec.tensor_name) && spec.output !== 'tensor')
    errors.push({ field: 'tensor_name', message: 'Tensor name is the name of the tensor of output tensor' })
  checkInt(errors, spec, 'max_tokens_per_minute', { min: 0, label: 'Max tokens per minute' })
  checkOneOf(errors, spec, 'image_detail', ['auto', 'low', 'high'], 'Image detail')
  if (spec.stream !== undefined && typeof spec.stream !== 'boolean')
    errors.push({ field: 'stream', message: 'Stream must be true or false' })
  else if (spec.stream === true && operation && !operation.streams)
    errors.push({ field: 'stream', message: `The answer of ${operationName} is not streamed: only chat and completion are` })
  checkInt(errors, spec, 'max_media_items', { min: 0, label: 'Max media items' })
  checkInt(errors, spec, 'num_instances', { min: 0, label: 'Num instances' })
  checkInt(errors, spec, 'timeout', { min: 0, label: 'Timeout' })
  checkInt(errors, spec, 'max_retries', { min: 0, label: 'Max retries' })
  checkInt(errors, spec, 'retry_backoff_ms', { min: 0, label: 'Retry backoff' })
  checkStatusList(errors, spec, 'retry_on')
  checkStringList(errors, spec, 'forward_headers')
  checkBreaker(errors, spec)

  const params = spec.params ?? {}
  const exprs = spec.param_exprs ?? {}
  if (!isMap(params)) errors.push({ field: 'params', message: 'Params must be a map' })
  if (!isMap(exprs)) errors.push({ field: 'param_exprs', message: 'Param expressions must be a map' })
  const inParams = (k) => isMap(params) && k in params
  const inExprs = (k) => isMap(exprs) && k in exprs
  if (isMap(exprs)) Object.entries(exprs).forEach(([k, v]) => {
    if (isBlank(v)) errors.push({ field: 'param_exprs', message: `param_exprs.${k}: expression is required` })
    if (inParams(k)) errors.push({ field: 'param_exprs', message: `"${k}" is in both params and param_exprs: set it in one` })
  })
  ;['stream', 'stream_options'].forEach((k) => {
    if (inParams(k) || inExprs(k))
      errors.push({ field: inParams(k) ? 'params' : 'param_exprs', message: `"${k}" cannot be set in params or param_exprs: use the stream setting of the node` })
  })
  if (isSet(spec.model) && (inParams('model') || inExprs('model')))
    errors.push({ field: 'model', message: '"model" is set both as model and in params or param_exprs: set it in one' })

  const messages = spec.messages
  const hasMessages = Array.isArray(messages) ? messages.length > 0 : isSet(messages)
  const messagesField = typeof operation?.messages === 'string' ? operation.messages : 'messages'
  if (hasMessages) {
    if (!Array.isArray(messages)) errors.push({ field: 'messages', message: 'The messages must be a YAML list' })
    else messages.forEach((m, i) => {
      const problem = openAIMessageProblem(m)
      if (problem) errors.push({ field: 'messages', message: `messages[${i}]: ${problem}` })
    })
    if (operation && !operation.messages)
      errors.push({ field: 'messages', message: `Operation ${operationName} takes no messages` })
    if (inParams(messagesField) || inExprs(messagesField))
      errors.push({ field: 'messages', message: `"${messagesField}" is set both by messages and in params or param_exprs: set it in one` })
  }
  // With input_expr the request, and its required fields, come with the event.
  if (operation && isBlank(spec.input_expr)) {
    operation.required.forEach((field) => {
      const fromMessages = !!operation.messages && field === messagesField
      const given = inParams(field) || inExprs(field) ||
        (field === 'model' && isSet(spec.model)) || (fromMessages && hasMessages)
      if (!given) {
        const where = field === 'model' ? 'model' : fromMessages ? 'messages' : 'params or param_exprs'
        errors.push({ field: field === 'model' ? 'model' : fromMessages ? 'messages' : 'params',
          message: `Operation ${operationName} needs "${field}": set it in ${where}` })
      }
    })
  }
}

function validateTransformNode(spec, errors) {
  const hasHeaders = spec.headers && Object.keys(spec.headers).length > 0
  const hasParts = spec.parts && Object.keys(spec.parts).length > 0
  if (isBlank(spec.expr) && !hasHeaders && !hasParts)
    errors.push({ field: 'expr', message: 'A transform needs an expression, headers or parts' })
  ;['headers', 'parts'].forEach((field) => {
    Object.entries(spec[field] || {}).forEach(([k, v]) => {
      if (isBlank(k)) errors.push({ field, message: `Every entry of ${field} needs a name` })
      else if (isBlank(v)) errors.push({ field, message: `${field}.${k}: expression is required` })
    })
  })
  checkInt(errors, spec, 'num_instances', { min: 0, label: 'Num instances' })
}

/** Name and parameters of one element of a media node's ops list, or an error message. */
export function mediaOpEntry(op) {
  if (typeof op === 'string') return { name: op, params: null }
  if (op && typeof op === 'object' && !Array.isArray(op)) {
    const keys = Object.keys(op)
    if (keys.length !== 1) return { error: 'an operation is a map with one key, its name' }
    const params = op[keys[0]]
    if (params !== null && params !== undefined && (typeof params !== 'object' || Array.isArray(params)))
      return { error: `the parameters of ${keys[0]} must be a map` }
    return { name: keys[0], params: params ?? null }
  }
  return { error: 'an operation is a name or a map with one key, its name' }
}

function validateMediaNode(spec, errors) {
  if (spec.ops !== undefined && !Array.isArray(spec.ops)) {
    errors.push({ field: 'ops', message: 'The operations must be a YAML list' })
  } else if (!Array.isArray(spec.ops) || spec.ops.length === 0) {
    errors.push({ field: 'ops', message: 'At least one operation is required' })
  } else {
    spec.ops.forEach((op, i) => {
      const entry = mediaOpEntry(op)
      if (entry.error) errors.push({ field: 'ops', message: `ops[${i}]: ${entry.error}` })
      else if (!MEDIA_OPS.includes(entry.name))
        errors.push({ field: 'ops', message: `ops[${i}]: unknown operation "${entry.name}"` })
    })
  }
  checkInt(errors, spec, 'num_instances', { min: 0, label: 'Num instances' })
}

/** Whether a media node may drop events (it has a `vad` operation). */
export function mediaDropsEvents(node) {
  if (node?.type !== 'service' || node?.config?.kind !== 'media') return false
  const ops = node.config.spec?.ops
  return Array.isArray(ops) && ops.some(op => mediaOpEntry(op).name === 'vad')
}

// ── Node ────────────────────────────────────────────────────────────────────
/**
 * Validates one node, without its children.
 * ctx: { parentType, insideBranch, otherNames } — see nodeContext() in the store.
 */
export function validateNode(data, ctx = {}) {
  const errors = []
  if (!data) return errors
  const { insideBranch = false, otherNames = [] } = ctx

  if (!NODE_TYPES.includes(data.type)) {
    errors.push({ field: 'type', message: `Unknown node type "${data.type}"` })
    return errors
  }
  if (data.name && otherNames.includes(data.name))
    errors.push({ field: 'name', message: `Another node is already named "${data.name}": names must be unique` })

  if (isSet(data.condition) && isSet(data.when))
    errors.push({ field: 'when', message: 'A branch has a JSONPath condition or a when expression, not both' })

  if (data.queue !== undefined && data.queue !== null) {
    const q = data.queue
    if (!Number.isInteger(q.size) || q.size < 1)
      errors.push({ field: 'queue', message: 'Queue size must be at least 1' })
    checkOneOf(errors, q, 'overflow', OVERFLOW_POLICIES, 'Queue overflow')
    // Only a valid dropping policy is a dropping queue: an invalid one
    // (BLOCK, say) is reported above, once.
    if (insideBranch && OVERFLOW_POLICIES.includes(q.overflow) && q.overflow !== 'block')
      errors.push({ field: 'queue', message: 'A queue inside an ensemble branch or a foreach cannot drop events: put it on the ensemble or foreach node' })
  }

  const spec = data.config?.spec || {}
  if (data.type === 'service') {
    const kind = data.config?.kind
    if (!NODE_KINDS.includes(kind))
      errors.push({ field: 'kind', message: `Unknown service kind "${kind ?? ''}"` })
    else checkKnownFields(errors, spec, SPEC_FIELDS.node[kind], `a ${kind} node`)
    if (kind === 'http')          validateHTTPNode(spec, errors)
    if (kind === 'websocket')     validateWSNode(spec, errors)
    if (kind === 'openinference') validateOINode(spec, errors)
    if (kind === 'openai')        validateOpenAINode(spec, errors)
    if (kind === 'transform')     validateTransformNode(spec, errors)
    if (kind === 'media')         validateMediaNode(spec, errors)
    if (kind === 'media' && insideBranch && mediaDropsEvents(data))
      errors.push({ field: 'ops', message: 'A node with vad may drop events, so it cannot be in an ensemble branch or a foreach' })
  }
  if (data.type === 'ensemble' || data.type === 'foreach')
    checkKnownFields(errors, spec, SPEC_FIELDS.node[data.type], `${data.type === 'ensemble' ? 'an' : 'a'} ${data.type} node`)
  if (data.type === 'ensemble') {
    // The application lowercases the merge mode before using it: every
    // check below uses the lowercased value.
    const mode = typeof spec.merge_mode === 'string' ? spec.merge_mode.toLowerCase() : spec.merge_mode
    if (!MERGE_MODES.includes(mode))
      errors.push({ field: 'merge_mode', message: `Merge mode must be one of: ${MERGE_MODES.join(', ')}` })
    if (mode === 'concat_template' && isBlank(spec.template))
      errors.push({ field: 'template', message: 'Template is required for concat_template mode' })
    if (mode === 'expr' && isBlank(spec.expr))
      errors.push({ field: 'expr', message: 'Expression is required for expr mode' })
    checkOneOf(errors, spec, 'on_error', ERROR_POLICIES, 'On error')
    checkInt(errors, spec, 'join_timeout_ms', { min: 0, label: 'Join timeout' })
    checkInt(errors, spec, 'max_pending', { min: 0, label: 'Max pending' })
  }
  if (data.type === 'foreach') {
    if (isBlank(spec.items))
      errors.push({ field: 'items', message: 'The items expression is required' })
    checkOneOf(errors, spec, 'on_error', ERROR_POLICIES, 'On error')
    checkInt(errors, spec, 'max_items', { min: 0, label: 'Max items' })
  }
  return errors
}

// ── Graph settings ──────────────────────────────────────────────────────────
export function validateExpressions(expressions) {
  const errors = []
  if (expressions === undefined || expressions === null) return errors
  if (typeof expressions !== 'object' || Array.isArray(expressions)) {
    errors.push({ field: 'expressions', message: 'expressions must be a map' })
    return errors
  }
  checkKnownFields(errors, expressions, ['cost_limit'], 'expressions', false)
  checkInt(errors, expressions, 'cost_limit', { min: 0, label: 'Expression cost limit' })
  return errors
}

export function validateMedia(media) {
  const errors = []
  if (media === undefined || media === null) return errors
  if (typeof media !== 'object' || Array.isArray(media)) {
    errors.push({ field: 'media', message: 'media must be a map' })
    return errors
  }
  checkKnownFields(errors, media, ['max_image_pixels'], 'media', false)
  checkInt(errors, media, 'max_image_pixels', { min: 0, label: 'Maximum image pixels' })
  return errors
}

// ── Full graph ──────────────────────────────────────────────────────────────

/**
 * Checks the structure the designer needs to display the graph: objects and
 * lists where they are expected. A graph that fails these checks cannot be
 * loaded; any other issue is reported by validateGraph and can be fixed in
 * the designer.
 */
export function checkGraphShape(graph) {
  const errors = []
  const isObj = (v) => v !== null && typeof v === 'object' && !Array.isArray(v)
  if (!isObj(graph)) return [{ path: '', message: 'The YAML must describe a map' }]
  if (!isObj(graph.input)) errors.push({ path: 'input', message: 'input is required and must be a map with a kind' })
  else if (typeof graph.input.kind !== 'string') errors.push({ path: 'input.kind', message: 'input.kind is required' })
  if (!isObj(graph.flow)) errors.push({ path: 'flow', message: 'flow is required and must be a map' })
  ;['output', 'error'].forEach((k) => {
    if (graph[k] !== undefined && graph[k] !== null && !isObj(graph[k]))
      errors.push({ path: k, message: `${k} must be a map` })
  })
  if (graph.outputs !== undefined && graph.outputs !== null &&
      (!Array.isArray(graph.outputs) || !graph.outputs.every(isObj)))
    errors.push({ path: 'outputs', message: 'outputs must be a list of sinks' })
  const walk = (node, path) => {
    if (!isObj(node)) { errors.push({ path, message: 'a node must be a map' }); return }
    if (node.nodes !== undefined && node.nodes !== null) {
      if (!Array.isArray(node.nodes)) errors.push({ path: `${path}.nodes`, message: 'nodes must be a list' })
      else node.nodes.forEach((child, i) => walk(child, `${path}.nodes[${i}]`))
    }
  }
  if (isObj(graph.flow)) walk(graph.flow, 'flow')
  return errors
}

const containsWebSocketNode = (node) =>
  (node?.type === 'service' && node?.config?.kind === 'websocket') ||
  (Array.isArray(node?.nodes) && node.nodes.some(containsWebSocketNode))

const nodeLabel = (node) => node?.name ? `"${node.name}"` : (node?.type ?? 'node')

export function validateGraph(graph) {
  const errors = []
  const err = (path, message) => errors.push({ path, message, severity: 'error' })
  const warn = (path, message) => errors.push({ path, message, severity: 'warning' })

  const shape = checkGraphShape(graph)
  if (shape.length) return shape.map(e => ({ ...e, severity: 'error' }))

  validateInput(graph.input).forEach(e => err('input', e.message))

  const outputs = graph.outputs || []
  const hasOutputs = !!graph.output || outputs.length > 0
  if (STREAM_ONLY_SOURCES.includes(graph.input.kind) && !hasOutputs)
    err('input', `The ${graph.input.kind} source has no request/reply mode: add an output`)

  if (graph.output) {
    if (outputs.length > 0)
      warn('output', 'output is ignored when outputs is present: move it into the outputs list')
    validateOutput(graph.output).forEach(e => err('output', e.message))
  }
  if (outputs.length > 0) {
    const seen = {}
    outputs.forEach((entry, i) => {
      const path = `outputs[${i}]`
      if (seen[entry.kind] !== undefined)
        err(path, `Duplicate ${entry.kind} output: each kind may appear once`)
      seen[entry.kind] = i
      validateOutput(entry).forEach(e => err(path, e.message))
    })
    if (!outputs.some(e => e.enabled === true))
      err('outputs', 'No output is enabled: enable at least one')
  }
  if (graph.error)
    validateOutput(graph.error).forEach(e => err('error', e.message))

  validateExpressions(graph.expressions).forEach(e => err('expressions', e.message))
  validateMedia(graph.media).forEach(e => err('media', e.message))

  // Flow
  const replies = !hasOutputs
  // Only the WebSocket source replies in flows that carry many events, where
  // a queue can fill: in HTTP request/reply mode every request has a flow of
  // its own.
  const longLivedReplies = replies && graph.input.kind === 'websocket'
  const names = new Set()
  const walk = (node, path, parentType, insideBranch) => {
    if (node.name) {
      if (names.has(node.name)) err(path, `Duplicate node name "${node.name}": names must be unique`)
      names.add(node.name)
    }
    validateNode(node, { parentType, insideBranch }).forEach(e => err(path, e.message))
    if (node.type === 'service' && node.config?.kind === 'openai' && isLiteralKey(node.config.spec?.api_key))
      warn(path, `The API key of ${nodeLabel(node)} is written in the graph: take it from the environment, as "\${OPENAI_API_KEY}"`)

    const children = Array.isArray(node.nodes) ? node.nodes : []
    const label = nodeLabel(node)
    if (node.type === 'sequence' && children.length === 0)
      err(path, `Sequence ${label} needs at least one child node`)
    if (node.type === 'foreach' && children.length === 0)
      err(path, `Foreach ${label} needs at least one child node`)
    if (node.type === 'ensemble' && children.length < 2)
      err(path, `Ensemble ${label} needs at least two child nodes`)
    if (node.type === 'switch') {
      if (children.length < 2) err(path, `Switch ${label} needs at least two branches`)
      const defaults = children.filter(c => !isSet(c.condition) && !isSet(c.when)).length
      if (defaults > 1) err(path, `Switch ${label} has ${defaults} branches without a condition: at most one may be the default`)
    }
    if (node.type === 'service' && children.length > 0)
      warn(path, `Service ${label} has child nodes, which are ignored`)
    if (node.type === 'foreach' && children.some(containsWebSocketNode))
      err(path, `Foreach ${label} contains a WebSocket node, whose results do not say which element they answer`)
    if (!insideBranch && replies && mediaDropsEvents(node))
      err(path, `Node ${label} may drop events (vad), so it cannot be used in a graph that replies to its caller: add an output`)
    // A dropping queue in a branch is reported by validateNode.
    if (!insideBranch && longLivedReplies && node.queue && OVERFLOW_POLICIES.includes(node.queue.overflow) && node.queue.overflow !== 'block')
      err(path, `Node ${label} has a queue that drops events, so it cannot be used in a WebSocket graph that replies to its caller: add an output, or use overflow block`)
    if (!CONTAINER_TYPES.includes(node.type) && node.type !== 'service') return

    const childInside = insideBranch || node.type === 'ensemble' || node.type === 'foreach'
    children.forEach((child, i) => walk(child, `${path}.nodes[${i}]`, node.type, childInside))
  }
  walk(graph.flow, 'flow', null, false)

  return errors
}

/** One line per issue, for messages and the YAML editor. */
export function formatIssues(issues) {
  return issues
    .map(e => `${e.severity === 'warning' ? 'warning: ' : ''}${e.path ? e.path + ': ' : ''}${e.message}`)
    .join('\n')
}
