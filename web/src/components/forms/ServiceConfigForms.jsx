// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Configuration forms of the service node kinds. Each takes the node's spec,
// setSpec (see fields.jsx) and the validation errors of the node.

import React, { useState } from 'react'
import yaml from 'js-yaml'
import {
  Box, TextField, Select, MenuItem, FormControl, InputLabel,
  Typography, IconButton, Paper, Stack, Alert,
} from '@mui/material'
import AddIcon    from '@mui/icons-material/Add'
import DeleteIcon from '@mui/icons-material/Delete'
import KVEditor from './KVEditor'
import ForwardHeadersField from './ForwardHeadersField'
import {
  NumField, TextInput, CodeField, SelectField, ListField, Section, Hint,
  RetryFields, BreakerFields, MappingField, fieldState,
} from './fields'
import { HTTP_METHODS, OPENAI_OPERATIONS, OPENAI_OUTPUTS, isLiteralKey } from '../../validate'

const DATATYPES = ['BOOL', 'INT8', 'UINT8', 'INT16', 'UINT16', 'INT32', 'UINT32',
                   'INT64', 'UINT64', 'FP16', 'FP32', 'FP64', 'BYTES']

const FieldErrors = ({ errors, field }) => {
  const messages = errors.filter(e => e.field === field).map(e => e.message)
  if (!messages.length) return null
  return (
    <Typography variant="caption" color="error" component="div" sx={{ mb: 1 }}>
      {messages.map((m, i) => <div key={i}>{m}</div>)}
    </Typography>
  )
}

// ── HTTP ────────────────────────────────────────────────────────────────────
export function HTTPForm({ spec, setSpec, errors }) {
  return (<>
    <TextInput label="URL" required value={spec.url} placeholder="https://api.example.com/endpoint"
      field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr 1fr', columnGap: 1 }}>
      <SelectField label="Method" value={(spec.method || 'POST').toUpperCase()} field="method" errors={errors}
        options={HTTP_METHODS.map(m => ({ value: m }))}
        onChange={(v) => setSpec('method', v)} />
      <NumField label="Num Instances" value={spec.num_instances} placeholder="1"
        field="num_instances" errors={errors} hint="Parallel calls"
        onChange={(v) => setSpec('num_instances', v)} />
      <NumField label="Timeout (s)" value={spec.timeout} placeholder="30"
        field="timeout" errors={errors} hint="Per attempt"
        onChange={(v) => setSpec('timeout', v)} />
    </Box>

    <Section title="Request" />
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="Header-Name"
      hint="Sent with every request; they override forwarded headers"
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <ForwardHeadersField spec={spec} setSpec={setSpec} errors={errors} />
    <KVEditor label="Query Params" value={spec.params || {}} keyPlaceholder="param"
      onChange={(v) => setSpec('params', Object.keys(v).length ? v : undefined)} />
    <ListField label="Forward Query Params" value={spec.forward_params} placeholder="none"
      field="forward_params" errors={errors}
      hint="Caller query parameters appended to the URL, comma-separated; * for all. Blank: none."
      onChange={(v) => setSpec('forward_params', v)} />

    <Section title="Mapping" />
    <MappingField direction="input" label="Request Body" spec={spec} setSpec={setSpec} errors={errors}
      exprPlaceholder={'{"image_b64": body.image_b64, "top_k": int(origin.fields.top_k)}'}
      exprHint="Over the incoming event: body, parts, headers, fields, origin, ..."
      templateHint="Functions: jp, json, tensor, raw" />
    <MappingField direction="output" label="Response" spec={spec} setSpec={setSpec} errors={errors}
      exprPlaceholder="body.detections.filter(d, d.score > 0.5)"
      exprHint="Over the service's response (body, headers, status); successful responses only"
      templateHint="Applied to successful responses only" />

    <Section title="Resilience" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} statusCodes />
    <BreakerFields spec={spec} setSpec={setSpec} errors={errors} />
  </>)
}

// ── WebSocket ───────────────────────────────────────────────────────────────
export function WSForm({ spec, setSpec, errors }) {
  return (<>
    <TextInput label="URL" required value={spec.url} placeholder="ws://example.com/ws"
      field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
    <SelectField label="Message Type" required value={spec.msg_type ?? ''} field="msg_type" errors={errors}
      options={[{ value: 1, label: '1 — Text' }, { value: 2, label: '2 — Binary' }]}
      onChange={(v) => setSpec('msg_type', v)} />
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="Header-Name"
      hint="Sent with the opening handshake"
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <KVEditor label="Query Params" value={spec.params || {}} keyPlaceholder="param"
      onChange={(v) => setSpec('params', Object.keys(v).length ? v : undefined)} />

    <Section title="Mapping" />
    <MappingField direction="input" label="Message Sent" spec={spec} setSpec={setSpec} errors={errors}
      exprPlaceholder="body.text" exprHint="Over the incoming event" />
    <MappingField direction="output" label="Message Received" spec={spec} setSpec={setSpec} errors={errors}
      exprPlaceholder="body.transcript"
      exprHint="Over a received message; body is the decoded JSON when it is an object or array" />

    <Section title="Reconnection" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} unlimited
      backoffHint="Initial back-off; doubles each attempt, up to 30 s. Default: 1000 ms" />
    <Hint>
      Replies are new events: in an ensemble branch they are joined by arrival order,
      and a WebSocket node cannot be used in a foreach.
    </Hint>
  </>)
}

// ── OpenInference ───────────────────────────────────────────────────────────

/** Tensor shape: comma-separated dimensions, -1 for any size. */
function ShapeField({ value, onChange }) {
  const [text, setText] = useState((value || []).join(', '))
  return (
    <TextField label="Shape" size="small" placeholder="1, -1, -1, 3" sx={{ gridColumn: '1 / -1' }}
      value={text} helperText="Comma-separated dimensions; -1 for any size"
      onChange={(e) => {
        setText(e.target.value)
        onChange(e.target.value.split(',').map(s => s.trim()).filter(s => /^-?\d+$/.test(s)).map(Number))
      }} />
  )
}

function TensorList({ label, tensors, onChange, withDataField, errors, field }) {
  const list = Array.isArray(tensors) ? tensors : []
  const mutate = (fn) => { const a = [...list]; fn(a); onChange(a) }
  return (
    <Box sx={{ mb: 2 }}>
      <Stack direction="row" alignItems="center" sx={{ mb: 0.5 }}>
        <Typography variant="caption" fontWeight={600} color="text.secondary" sx={{ flex: 1 }}>{label}</Typography>
        <IconButton size="small" title="Add tensor"
          onClick={() => mutate((a) => a.push({ name: '', datatype: 'FP32', shape: [1] }))}>
          <AddIcon fontSize="small" />
        </IconButton>
      </Stack>
      <FieldErrors errors={errors} field={field} />
      {list.map((ts, idx) => (
        <Paper key={idx} variant="outlined" sx={{ p: 1.5, mb: 1 }}>
          <Stack direction="row" justifyContent="space-between" alignItems="center" sx={{ mb: 1 }}>
            <Typography variant="caption" fontWeight={600}>Tensor {idx + 1}</Typography>
            <IconButton size="small" color="error" onClick={() => mutate((a) => a.splice(idx, 1))}>
              <DeleteIcon fontSize="small" />
            </IconButton>
          </Stack>
          <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 1 }}>
            <TextField label="Name" size="small" value={ts.name || ''} placeholder="tensor_name"
              onChange={(e) => mutate((a) => { a[idx] = { ...a[idx], name: e.target.value } })} />
            <FormControl size="small">
              <InputLabel>Data Type</InputLabel>
              <Select value={ts.datatype || 'FP32'} label="Data Type"
                onChange={(e) => mutate((a) => { a[idx] = { ...a[idx], datatype: e.target.value } })}>
                {DATATYPES.map(dt => <MenuItem key={dt} value={dt}>{dt}</MenuItem>)}
              </Select>
            </FormControl>
            <ShapeField value={ts.shape}
              onChange={(shape) => mutate((a) => { a[idx] = { ...a[idx], shape } })} />
            {withDataField && (
              <TextField label="Data Field (optional)" size="small" placeholder="field name"
                sx={{ gridColumn: '1 / -1' }}
                helperText="JSON field holding this tensor's data. Empty: the whole body."
                value={ts.data_field || ''}
                onChange={(e) => mutate((a) => {
                  const t = { ...a[idx], data_field: e.target.value }
                  if (!t.data_field) delete t.data_field
                  a[idx] = t
                })} />
            )}
          </Box>
        </Paper>
      ))}
    </Box>
  )
}

/** List of { name, <valueKey> } entries: the input templates or expressions of tensors. */
function NamedCodeList({ label, items, onChange, valueKey, valueLabel, placeholder, tensorNames, errors, field, hint }) {
  const list = Array.isArray(items) ? items : []
  const mutate = (fn) => { const a = [...list]; fn(a); onChange(a.length ? a : undefined) }
  return (
    <Box sx={{ mb: 2 }}>
      <Stack direction="row" alignItems="center" sx={{ mb: 0.5 }}>
        <Typography variant="caption" fontWeight={600} color="text.secondary" sx={{ flex: 1 }}>{label}</Typography>
        <IconButton size="small" title="Add"
          onClick={() => mutate((a) => a.push({ name: tensorNames[0] || '', [valueKey]: '' }))}>
          <AddIcon fontSize="small" />
        </IconButton>
      </Stack>
      {hint && <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 0.5 }}>{hint}</Typography>}
      <FieldErrors errors={errors} field={field} />
      {list.map((it, idx) => (
        <Paper key={idx} variant="outlined" sx={{ p: 1.5, mb: 1 }}>
          <Stack direction="row" spacing={1} alignItems="center" sx={{ mb: 1 }}>
            <FormControl size="small" sx={{ flex: 1 }}>
              <InputLabel>Input Tensor</InputLabel>
              <Select value={it.name || ''} label="Input Tensor"
                onChange={(e) => mutate((a) => { a[idx] = { ...a[idx], name: e.target.value } })}>
                {[...new Set([...tensorNames, it.name].filter(Boolean))].map(n => (
                  <MenuItem key={n} value={n}>{n}</MenuItem>
                ))}
              </Select>
            </FormControl>
            <IconButton size="small" color="error" onClick={() => mutate((a) => a.splice(idx, 1))}>
              <DeleteIcon fontSize="small" />
            </IconButton>
          </Stack>
          <TextField label={valueLabel} multiline minRows={2} size="small" fullWidth
            value={it[valueKey] || ''} placeholder={placeholder}
            InputProps={{ sx: { fontFamily: '"Fira Code","Courier New",monospace', fontSize: '0.8rem' } }}
            onChange={(e) => mutate((a) => { a[idx] = { ...a[idx], [valueKey]: e.target.value } })} />
        </Paper>
      ))}
    </Box>
  )
}

export function OIForm({ spec, setSpec, errors }) {
  const tensorNames = (Array.isArray(spec.input_tensor_spec) ? spec.input_tensor_spec : [])
    .map(t => t?.name).filter(Boolean)
  const [outMode, setOutMode] = useState(spec.output_expr ? 'expr' : spec.output_template ? 'template' : 'none')
  return (<>
    <Box sx={{ display: 'grid', gridTemplateColumns: '2fr 1fr', columnGap: 1 }}>
      <TextInput label="Address" required value={spec.address} placeholder="triton:8001"
        field="address" errors={errors} hint="Server address (host:port)"
        onChange={(v) => setSpec('address', v)} />
      <SelectField label="Protocol" value={(spec.protocol || 'grpc').toLowerCase()} field="protocol" errors={errors}
        options={[{ value: 'grpc', label: 'gRPC' }, { value: 'rest', label: 'REST' }]}
        onChange={(v) => setSpec('protocol', v === 'grpc' ? undefined : v)} />
    </Box>
    <Box sx={{ display: 'grid', gridTemplateColumns: '2fr 1fr', columnGap: 1 }}>
      <TextInput label="Model Name" required value={spec.model_name} placeholder="my-model"
        field="model_name" errors={errors} onChange={(v) => setSpec('model_name', v)} />
      <TextInput label="Model Version" value={spec.model_version} placeholder="latest"
        onChange={(v) => setSpec('model_version', v)} />
    </Box>
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <NumField label="Num Instances" value={spec.num_instances} placeholder="1"
        field="num_instances" errors={errors} hint="Parallel requests. Default: 1"
        onChange={(v) => setSpec('num_instances', v)} />
      <NumField label="Timeout (s)" value={spec.timeout} placeholder="30"
        field="timeout" errors={errors} hint="Default: 30 s"
        onChange={(v) => setSpec('timeout', v)} />
    </Box>
    <KVEditor label="Model Parameters" value={spec.params || {}} keyPlaceholder="param" typed
      error={errors.find(e => e.field === 'params')?.message}
      hint="Sent with every request. Numbers and true/false are sent as such; fractional numbers as text."
      onChange={(v) => setSpec('params', Object.keys(v).length ? v : undefined)} />

    <Section title="Tensors" />
    <TensorList label="Input Tensors *" tensors={spec.input_tensor_spec} withDataField
      field="input_tensor_spec" errors={errors}
      onChange={(a) => setSpec('input_tensor_spec', a)} />
    <TensorList label="Output Tensors" tensors={spec.output_tensor_spec}
      field="output_tensor_spec" errors={errors}
      onChange={(a) => setSpec('output_tensor_spec', a)} />
    <Hint>
      Output tensors become named parts of the resulting event, named like the outputs.
      An input with neither an expression nor a template is taken from a tensor the event
      carries (a part with its name, or the content).
    </Hint>

    <Section title="Mapping" />
    <NamedCodeList label="Input Expressions" items={spec.input_exprs} valueKey="expr"
      valueLabel="Expression" placeholder="pixels(body)" tensorNames={tensorNames}
      field="input_exprs" errors={errors}
      hint="Produce the data of an input tensor from the event: a tensor, bytes, a flat list or a value"
      onChange={(a) => setSpec('input_exprs', a)} />
    <NamedCodeList label="Input Templates" items={spec.input_templates} valueKey="template"
      valueLabel="Template" placeholder="Go text/template producing a flat JSON array" tensorNames={tensorNames}
      field="input_templates" errors={errors}
      onChange={(a) => setSpec('input_templates', a)} />
    <SelectField label="Response" value={outMode} field="output_expr" errors={errors}
      options={[
        { value: 'none', label: 'None — the response document' },
        { value: 'expr', label: 'Expression (CEL)' },
        { value: 'template', label: 'Go template' },
      ]}
      onChange={(m) => {
        setOutMode(m)
        setSpec({
          output_expr: m === 'expr' ? spec.output_expr : undefined,
          output_template: m === 'template' ? spec.output_template : undefined,
        })
      }} />
    {outMode === 'expr' && (
      <CodeField label="Response: Expression" value={spec.output_expr}
        placeholder="parts.probabilities.shape" hint="Over the response document; output tensors are in parts"
        onChange={(v) => setSpec('output_expr', v)} />
    )}
    {outMode === 'template' && (
      <CodeField label="Response: Template" value={spec.output_template}
        placeholder="Go text/template for the inference response"
        onChange={(v) => setSpec('output_template', v)} />
    )}

    <Section title="Resilience" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} />
    <BreakerFields spec={spec} setSpec={setSpec} errors={errors} />
  </>)
}

// ── OpenAI ──────────────────────────────────────────────────────────────────

/**
 * A setting edited as YAML: a list (messages) or a map (params). Text that
 * does not parse, or is not of the expected shape, is kept as text, so that
 * validation reports it.
 */
function YamlField({ label, value, onChange, shape, field, errors, placeholder, hint, rows = 4 }) {
  const dump = (v) => {
    if (typeof v === 'string') return v
    if (v === undefined || v === null) return ''
    if (shape === 'map' && Object.keys(v).length === 0) return ''
    if (shape === 'list' && v.length === 0) return ''
    return yaml.dump(v, { indent: 2, flowLevel: 3, lineWidth: 120 })
  }
  const [text, setText] = useState(dump(value))
  const [parseError, setParseError] = useState(null)
  const { error, helperText } = fieldState(errors, field)
  return (
    <TextField label={label} size="small" fullWidth multiline minRows={rows}
      value={text} placeholder={placeholder}
      error={!!parseError || error}
      helperText={parseError || helperText || hint}
      InputProps={{ sx: { fontFamily: '"Fira Code","Courier New",monospace', fontSize: '0.8rem' } }}
      onChange={(e) => {
        const t = e.target.value
        setText(t)
        try {
          const parsed = yaml.load(t)
          if (parsed === undefined || parsed === null) { setParseError(null); onChange(undefined); return }
          const ok = shape === 'list' ? Array.isArray(parsed)
            : (typeof parsed === 'object' && !Array.isArray(parsed))
          if (!ok) { setParseError(shape === 'list' ? 'Write a YAML list' : 'Write a YAML map'); onChange(t); return }
          setParseError(null)
          onChange(parsed)
        } catch (err) {
          setParseError(`Invalid YAML: ${err.reason || err.message}`)
          onChange(t)
        }
      }}
      sx={{ mb: 2 }} />
  )
}

export function OpenAIForm({ spec, setSpec, errors }) {
  const operationName = spec.operation || 'chat'
  const operation = OPENAI_OPERATIONS[operationName]
  const kvError = (field) => errors.find(e => e.field === field)?.message
  return (<>
    <TextInput label="Base URL" required value={spec.base_url}
      placeholder="https://api.openai.com/v1" field="base_url" errors={errors}
      hint="Address of the API up to its version: http://vllm:8000/v1, http://localhost:11434/v1 (Ollama)"
      onChange={(v) => setSpec('base_url', v)} />
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <SelectField label="Operation" value={operationName} field="operation" errors={errors}
        options={Object.keys(OPENAI_OPERATIONS).map(o => ({ value: o }))}
        onChange={(v) => setSpec('operation', v === 'chat' ? undefined : v)} />
      <TextInput label="Model" value={spec.model} placeholder="gpt-4.1-mini" field="model" errors={errors}
        hint="Sets the model of every request" onChange={(v) => setSpec('model', v)} />
    </Box>
    <TextInput label="API Key" value={spec.api_key} placeholder="${OPENAI_API_KEY}" field="api_key" errors={errors}
      hint="Sent as Authorization: Bearer. Take it from the environment: ${OPENAI_API_KEY}. Blank: not sent."
      onChange={(v) => setSpec('api_key', v)} />
    {isLiteralKey(spec.api_key) && (
      <Alert severity="warning" sx={{ mb: 2 }}>
        The key is written in the graph, and will be in every copy of the file.
        Write <code>{'${OPENAI_API_KEY}'}</code> and set the variable where the graph runs.
      </Alert>
    )}

    {operation?.messages && (<>
      <Section title="Messages" />
      <YamlField label={operationName === 'responses' ? 'Messages (YAML list; sent as input)' : 'Messages (YAML list)'} shape="list" value={spec.messages} field="messages" errors={errors} rows={6}
        placeholder={'- role: system\n  content: "You describe pictures in one sentence."\n- role: user\n  content:\n    - text: "What is in this picture?"\n    - expr: body'}
        hint="role and content (literal text, or a list of text and expr entries), or expr giving messages. Pictures and audio an expression gives are sent as image and audio parts."
        onChange={(v) => setSpec('messages', v)} />
      <SelectField label="Image Detail" value={spec.image_detail ?? ''} field="image_detail" errors={errors}
        options={[{ value: '', label: 'Not sent' }, { value: 'auto' }, { value: 'low' }, { value: 'high' }]}
        onChange={(v) => setSpec('image_detail', v)} />
    </>)}

    <Section title="Request" />
    <YamlField label="Params (YAML map)" shape="map" value={spec.params} field="params" errors={errors}
      placeholder={'temperature: 0\nmax_tokens: 200'}
      hint="Fields of the request, sent as they are, under the names of the API"
      onChange={(v) => setSpec('params', v)} />
    <KVEditor label="Param Expressions" value={spec.param_exprs || {}} keyPlaceholder="input"
      valuePlaceholder="expression" error={kvError('param_exprs')}
      hint="Fields of the request computed from the event"
      onChange={(v) => setSpec('param_exprs', Object.keys(v).length ? v : undefined)} />
    <CodeField label="Input Expression" value={spec.input_expr} field="input_expr" errors={errors}
      placeholder="body" hint="Gives the whole request as a map (a caller's request); the settings above are added to it"
      onChange={(v) => setSpec('input_expr', v)} />
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="OpenAI-Organization"
      hint="Sent with every request; they override the others, Authorization included"
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <KVEditor label="Query Params" value={spec.query || {}} keyPlaceholder="api-version"
      onChange={(v) => setSpec('query', Object.keys(v).length ? v : undefined)} />
    <ForwardHeadersField spec={spec} setSpec={setSpec} errors={errors} defaultNone />
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <TextInput label="Path" value={spec.path} placeholder="that of the operation" field="path" errors={errors}
        hint="Replaces the path of the operation" onChange={(v) => setSpec('path', v)} />
      <NumField label="Max Media Items" value={spec.max_media_items} placeholder="16"
        field="max_media_items" errors={errors} hint="Pictures and audio per request"
        onChange={(v) => setSpec('max_media_items', v)} />
    </Box>

    <Section title="Result" />
    <SelectField label="Output" value={spec.output || 'response'} field="output" errors={errors}
      options={OPENAI_OUTPUTS
        .filter(o => o === 'response' || (o === 'text' && operation?.text) || (o === 'json' && operation?.json)
          || (o === 'tensor' && operationName === 'embeddings'))
        .map(o => ({ value: o, label: { response: 'response — the document', text: 'text — the text of the answer',
          json: 'json — the JSON in the answer', tensor: 'tensor — the vectors as an FP32 tensor' }[o] }))}
      onChange={(v) => setSpec({ output: v === 'response' ? undefined : v, tensor_name: v === 'tensor' ? spec.tensor_name : undefined })} />
    {spec.output === 'tensor' && (
      <TextInput label="Tensor Name" value={spec.tensor_name} placeholder="embeddings" field="tensor_name" errors={errors}
        hint="The name of the tensor [inputs, dimensions], as the input of the model that takes it"
        onChange={(v) => setSpec('tensor_name', v)} />
    )}
    <CodeField label="Output Expression" value={spec.output_expr} field="output_expr" errors={errors}
      placeholder={{ embeddings: 'body.data.map(d, d.embedding)', speech: 'body', transcription: '{"text": body}' }[operationName] ?? '{"answer": body}'}
      hint="Over the result: body, the headers of the response (x-openai-*), parts and origin of the event"
      onChange={(v) => setSpec('output_expr', v)} />
    <TextInput label="Output Part" value={spec.output_part} placeholder="the content of the event"
      field="output_part" errors={errors}
      hint="Store the result as this named part and keep the content. Blank: the result becomes the content."
      onChange={(v) => setSpec('output_part', v)} />
    {operation?.streams && (
      <SelectField label="Stream" value={spec.stream === true ? 'yes' : 'no'} field="stream" errors={errors}
        hint="Streamed, the answer is assembled into the same document; the timeout is then the silence allowed between two pieces"
        options={[{ value: 'no', label: 'No — one document' }, { value: 'yes', label: 'Yes — streamed and assembled' }]}
        onChange={(v) => setSpec('stream', v === 'yes' ? true : undefined)} />
    )}
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <NumField label="Num Instances" value={spec.num_instances} placeholder="1"
        field="num_instances" errors={errors} hint="Parallel calls"
        onChange={(v) => setSpec('num_instances', v)} />
      <NumField label="Timeout (s)" value={spec.timeout} placeholder="60"
        field="timeout" errors={errors} hint={spec.stream ? 'Between two pieces of the answer. Default: 60 s' : 'Per attempt. Default: 60 s'}
        onChange={(v) => setSpec('timeout', v)} />
    </Box>

    <Section title="Resilience" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} statusCodes />
    <Hint>Default retry statuses: 429, 500, 502, 503, 504. A Retry-After header is honoured.</Hint>
    <NumField label="Max Tokens per Minute" value={spec.max_tokens_per_minute} placeholder="no limit"
      field="max_tokens_per_minute" errors={errors}
      hint="Refuse events (429) while the service has reported this many tokens in the last minute"
      onChange={(v) => setSpec('max_tokens_per_minute', v)} />
    <BreakerFields spec={spec} setSpec={setSpec} errors={errors} />
  </>)
}

// ── Transform ───────────────────────────────────────────────────────────────
export function TransformForm({ spec, setSpec, errors }) {
  const kvError = (field) => errors.find(e => e.field === field)?.message
  return (<>
    <CodeField label="Body Expression" value={spec.expr} field="expr" errors={errors}
      placeholder={'with(body, "detections", body.detections.filter(d, d.score > 0.5))'}
      hint="Produces the body of the resulting event. Blank: the body is passed on unchanged."
      onChange={(v) => setSpec('expr', v)} />
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="X-Header"
      valuePlaceholder="expression" error={kvError('headers')}
      hint="Expression per header, producing a string or a number. Other headers are kept."
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <KVEditor label="Parts" value={spec.parts || {}} keyPlaceholder="image"
      valuePlaceholder="expression" error={kvError('parts')}
      hint="Expression per named part (an image, a tensor, any value later nodes read in parts)"
      onChange={(v) => setSpec('parts', Object.keys(v).length ? v : undefined)} />
    <NumField label="Num Instances" value={spec.num_instances} placeholder="1"
      field="num_instances" errors={errors}
      hint="Events transformed in parallel. Default: 1, which also keeps events in order"
      onChange={(v) => setSpec('num_instances', v)} />
  </>)
}

// ── Media ───────────────────────────────────────────────────────────────────

/** The ops list, edited as YAML. Text that does not parse is kept as text, so validation reports it. */
function OpsField({ value, onChange, errors }) {
  const [text, setText] = useState(
    Array.isArray(value) && value.length ? yaml.dump(value, { indent: 2, flowLevel: 2 }) : (typeof value === 'string' ? value : ''))
  const [parseError, setParseError] = useState(null)
  const { error, helperText } = fieldState(errors, 'ops')
  return (<>
    <TextField label="Operations (YAML list)" size="small" fullWidth multiline minRows={5} required
      value={text}
      placeholder={'- resize: {width: 224, height: 224}\n- to_tensor:\n    name: input__0\n    scale: 0.00392156862745098'}
      error={!!parseError || error}
      helperText={parseError || helperText || 'One operation per item: a name (decode), or a map with the name and its parameters'}
      InputProps={{ sx: { fontFamily: '"Fira Code","Courier New",monospace', fontSize: '0.8rem' } }}
      onChange={(e) => {
        const t = e.target.value
        setText(t)
        try {
          const parsed = yaml.load(t)
          if (parsed === undefined || parsed === null) { setParseError(null); onChange([]) }
          else if (!Array.isArray(parsed)) { setParseError('The operations must be a YAML list'); onChange(t) }
          else { setParseError(null); onChange(parsed) }
        } catch (err) {
          setParseError(`Invalid YAML: ${err.reason || err.message}`)
          onChange(t)
        }
      }}
      sx={{ mb: 1 }} />
    <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 2 }}>
      Image: decode, encode, crop, resize, color, blur, pixelate, draw_boxes, to_tensor, from_tensor.
      Audio: resample, pcm, pad_or_trim, vad, wav, to_tensor.
      Boxes given as a string are expressions.
    </Typography>
  </>)
}

export function MediaForm({ spec, setSpec, errors }) {
  return (<>
    <TextInput label="Input" value={spec.input} placeholder="the content of the event"
      field="input" errors={errors}
      hint="Expression giving the value to work on, e.g. parts.image or image(base64.decode(body.image_b64))"
      onChange={(v) => setSpec('input', v)} />
    <OpsField value={spec.ops} errors={errors} onChange={(v) => setSpec('ops', v)} />
    {Array.isArray(spec.ops) && spec.ops.some(op => op === 'vad' || (op && typeof op === 'object' && 'vad' in op)) && (
      <Alert severity="info" sx={{ mb: 2 }}>
        With <code>vad</code> the node drops audio without speech: it cannot be used in a graph
        that replies to its caller, in an ensemble branch or in a foreach.
      </Alert>
    )}
    <TextInput label="Output Part" value={spec.output_part} placeholder="the content of the event"
      field="output_part" errors={errors}
      hint="Store the result as this named part and keep the content. Blank: the result becomes the content."
      onChange={(v) => setSpec('output_part', v)} />
    <NumField label="Num Instances" value={spec.num_instances} placeholder="1"
      field="num_instances" errors={errors}
      hint="Events processed in parallel. Default: 1, which also keeps events in order"
      onChange={(v) => setSpec('num_instances', v)} />
  </>)
}

