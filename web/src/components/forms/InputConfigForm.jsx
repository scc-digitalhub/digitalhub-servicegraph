// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import { Box, TextField } from '@mui/material'
import { NumField, TextInput, ListField, SelectField, Section, Hint, specSetter } from './fields'
import { STREAM_ONLY_SOURCES } from '../../store/graphStore'

function InputConfigForm({ data, onChange, errors = [] }) {
  const spec = data.spec || {}
  const setSpec = specSetter(spec, (s) => onChange({ ...data, spec: s }))
  const num = (label, key, placeholder, hint) => (
    <NumField key={key} label={label} value={spec[key]} placeholder={placeholder} hint={hint}
      field={key} errors={errors} onChange={(v) => setSpec(key, v)} />
  )

  const listener = () => (<>
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      {num('Port', 'port', '8080', 'Default: 8080. 0: any free port')}
      <TextInput label="Host" value={spec.host} placeholder="all interfaces"
        field="host" errors={errors} hint='"127.0.0.1": local connections only'
        onChange={(v) => setSpec('host', v)} />
    </Box>
  </>)

  const renderHTTP = () => (<>
    {listener()}
    {num('Read Timeout (s)',    'read_timeout',    '10',       'Default: 10 s')}
    {num('Process Timeout (s)', 'process_timeout', '30',       'Time allowed to process a request. Default: 30 s')}
    {num('Write Timeout (s)',   'write_timeout',   '35',       'Time allowed to handle a request; keep it above the process timeout. Default: process timeout + 5 s')}
    {num('Max Input Size (B)',  'max_input_size',  '10485760', 'A larger request is rejected with 413. Default: 10 MB')}
    <ListField label="Response Headers" value={spec.response_headers}
      placeholder="X-Ensemble-Failed-Branches" field="response_headers" errors={errors}
      hint="Headers of the result copied to the reply in request/reply mode, comma-separated (besides Content-Type, Content-Language, Content-Disposition, Retry-After)"
      onChange={(v) => setSpec('response_headers', v)} />
  </>)

  const renderWebSocket = () => (<>
    {listener()}
    {num('Capacity', 'capacity', '10', 'Maximum number of concurrent client connections. Default: 10')}
    {num('Max Message Size (B)', 'max_message_size', '10485760', 'Largest message accepted from a client. Default: 10 MB')}
    <Hint>Clients connect to the <code>/ws</code> path.</Hint>
  </>)

  const reconnect = (backoffKey) => (<>
    <Section title="Reconnection" />
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      {num('Max Retries', 'max_retries', '0', 'Consecutive attempts; 0 = unlimited')}
      {num('Retry Backoff (ms)', backoffKey, '1000', 'Doubles each attempt, up to 30 s')}
    </Box>
  </>)

  const renderMJPEG = () => (<>
    <TextInput label="URL" required value={spec.url} placeholder="http://camera-host/mjpeg"
      field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
    {num('Frame Interval', 'frame_interval', '1', 'Process every Nth frame. Default: 1')}
    {num('Read Timeout (s)', 'read_timeout', '10', 'Wait for the connection or the next frame before reconnecting. Default: 10 s')}
    {reconnect('retry_backoff_ms')}
  </>)

  const renderRTSP = () => {
    const mediaType = spec.media_type || 'video'
    const isVideo = mediaType === 'video'
    return (<>
      <TextInput label="URL" required value={spec.url} placeholder="rtsp://camera-host/stream"
        field="url" errors={errors} onChange={(v) => setSpec('url', v)} />
      <SelectField label="Media Type" required value={mediaType} field="media_type" errors={errors}
        options={[{ value: 'video', label: 'Video' }, { value: 'audio', label: 'Audio' }]}
        onChange={(v) => setSpec('media_type', v)} />
      {isVideo && num('Frame Interval', 'frame_interval', '1', 'Emit one of every N frames. Default: 1')}
      {isVideo && num('JPEG Quality', 'jpeg_quality', '80', 'Quality when an H.264 frame is encoded as JPEG (1–100). Default: 80')}
      {!isVideo && num('Audio Max Size (B)', 'audio_max_size', '1048576', 'Rolling audio buffer size. Default: 1 MB')}
      {!isVideo && num('Audio Processing Interval (ms)', 'audio_processing_interval', '1000', 'Interval at which audio is emitted. Default: 1000 ms')}
      {!isVideo && num('Audio Chunk Size (B)', 'audio_chunk_size', '0', 'Bytes emitted per interval from the tail of the buffer; 0 = whole buffer. At most the max size')}
      {reconnect('retry_backoff_ms')}
    </>)
  }

  return (
    <Box>
      <TextField label="Source Type" size="small" fullWidth disabled
        value={data.kind} sx={{ mb: 2 }} />
      {STREAM_ONLY_SOURCES.includes(data.kind) && (
        <Hint>This source produces a stream and has no request/reply mode: the graph needs an output.</Hint>
      )}
      {data.kind === 'http'      && renderHTTP()}
      {data.kind === 'websocket' && renderWebSocket()}
      {data.kind === 'mjpeg'     && renderMJPEG()}
      {data.kind === 'rtsp'      && renderRTSP()}
    </Box>
  )
}

export default InputConfigForm
