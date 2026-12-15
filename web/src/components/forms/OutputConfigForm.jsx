// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import { Box, TextField, FormControlLabel, Switch } from '@mui/material'
import KVEditor from './KVEditor'
import { NumField, TextInput, SelectField, Section, Hint, RetryFields, specSetter } from './fields'
import ForwardHeadersField from './ForwardHeadersField'

/**
 * Sink configuration.
 *   entry: the sink is an entry of the outputs list, with an enabled flag
 */
function OutputConfigForm({ data, onChange, errors = [], entry = false }) {
  const spec = data.spec || {}
  const setSpec = specSetter(spec, (s) => onChange({ ...data, spec: s }))

  const renderFile = () => (
    <TextInput label="File Name" required value={spec.file_name} placeholder="output.txt"
      field="file_name" errors={errors} onChange={(v) => setSpec('file_name', v)} />
  )

  const renderFolder = () => (<>
    <TextInput label="Folder Path" required value={spec.folder_path} placeholder="./output"
      field="folder_path" errors={errors} onChange={(v) => setSpec('folder_path', v)} />
    <TextInput label="Filename Pattern" required value={spec.filename_pattern} placeholder="event_{counter}.json"
      field="filename_pattern" errors={errors}
      hint="{counter} or {index}, {timestamp}, {timestamp_ms}, {timestamp_ns}"
      onChange={(v) => setSpec('filename_pattern', v)} />
  </>)

  const renderWebhook = () => (<>
    <TextInput label="URL" required value={spec.url} placeholder="https://example.com/webhook"
      field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <NumField label="Parallelism" value={spec.parallelism} placeholder="1"
        field="parallelism" errors={errors} hint="Concurrent requests. Default: 1"
        onChange={(v) => setSpec('parallelism', v)} />
      <NumField label="Timeout (s)" value={spec.timeout} placeholder="30"
        field="timeout" errors={errors} hint="Per delivery attempt. Default: 30 s"
        onChange={(v) => setSpec('timeout', v)} />
    </Box>
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="Header-Name"
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <KVEditor label="Query Params" value={spec.params || {}} keyPlaceholder="param"
      onChange={(v) => setSpec('params', Object.keys(v).length ? v : undefined)} />
    <ForwardHeadersField spec={spec} setSpec={setSpec} errors={errors} />
    <Section title="Retries" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} statusCodes />
    <Hint>A delivery that still fails after its retries is logged.</Hint>
  </>)

  const renderWebSocket = () => (<>
    <TextInput label="URL" required value={spec.url} placeholder="ws://example.com/ws"
      field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
    <SelectField label="Message Type" value={spec.msg_type ?? 1} field="msg_type" errors={errors}
      options={[{ value: 1, label: '1 — Text' }, { value: 2, label: '2 — Binary' }]}
      onChange={(v) => setSpec('msg_type', v)} />
    <KVEditor label="Headers" value={spec.headers || {}} keyPlaceholder="Header-Name"
      onChange={(v) => setSpec('headers', Object.keys(v).length ? v : undefined)} />
    <KVEditor label="Query Params" value={spec.params || {}} keyPlaceholder="param"
      onChange={(v) => setSpec('params', Object.keys(v).length ? v : undefined)} />
    <Section title="Reconnection" />
    <RetryFields spec={spec} setSpec={setSpec} errors={errors} unlimited
      backoffHint="Initial back-off; doubles each attempt, up to 30 s. Default: 1000 ms" />
  </>)

  const renderMJPEG = () => (<>
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <NumField label="Port" value={spec.port} placeholder="8091" field="port" errors={errors}
        hint="Default: 8091" onChange={(v) => setSpec('port', v)} />
      <TextInput label="Path" value={spec.path} placeholder="/stream" field="path" errors={errors}
        hint="Default: /stream" onChange={(v) => setSpec('path', v)} />
    </Box>
    <TextInput label="Host" value={spec.host} placeholder="all interfaces" field="host" errors={errors}
      hint='"127.0.0.1": local connections only' onChange={(v) => setSpec('host', v)} />
    <Hint>Serves the JPEG frames of the events as a live stream at http://&lt;host&gt;:&lt;port&gt;&lt;path&gt;.</Hint>
  </>)

  return (
    <Box>
      <TextField label="Sink Type" size="small" fullWidth disabled
        value={data.kind} sx={{ mb: 2 }} />
      {entry && (
        <>
          <FormControlLabel sx={{ mb: 0.5 }}
            control={<Switch checked={data.enabled === true}
              onChange={(e) => onChange({ ...data, enabled: e.target.checked })} />}
            label="Enabled" />
          <Hint>
            A disabled output can be enabled at run time with <code>outputs.{data.kind}.enabled=true</code>;
            its settings are overridden with <code>outputs.{data.kind}.&lt;setting&gt;=value</code>.
          </Hint>
        </>
      )}
      {data.kind === 'file'      && renderFile()}
      {data.kind === 'folder'    && renderFolder()}
      {data.kind === 'webhook'   && renderWebhook()}
      {data.kind === 'websocket' && renderWebSocket()}
      {data.kind === 'mjpeg'     && renderMJPEG()}
      {['stdout', 'ignore', 'errorlog'].includes(data.kind) && (
        <Hint>No additional configuration required for this sink type.</Hint>
      )}
    </Box>
  )
}

export default OutputConfigForm
