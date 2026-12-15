// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React, { useState } from 'react'
import {
  Box, Typography, FormControl, InputLabel,
  Select, MenuItem, Button, Paper, Stack, IconButton, Tooltip, Switch, Chip,
} from '@mui/material'
import SettingsIcon from '@mui/icons-material/Settings'
import AddIcon      from '@mui/icons-material/Add'
import DeleteIcon   from '@mui/icons-material/Delete'
import ListIcon     from '@mui/icons-material/FormatListBulleted'
import {
  useGraphStore, SINK_KINDS, ERROR_SINK_KINDS, SINK_DEFAULTS, SINK_DESCRIPTIONS, STREAM_ONLY_SOURCES,
} from '../store/graphStore'

const defaultSpec = (kind) => JSON.parse(JSON.stringify(SINK_DEFAULTS[kind] || {}))

/** A sink with an optional enabled switch, a configure button and a delete button. */
function SinkRow({ kind, enabled, onToggle, onConfigure, onDelete, extra, label }) {
  return (
    <Paper variant="outlined" sx={{ px: 1, py: 0.5, mb: 1, opacity: enabled === false ? 0.6 : 1 }}>
      <Stack direction="row" alignItems="center" spacing={0.5}>
        {onToggle && (
          <Tooltip title={enabled ? 'Enabled: receives every event' : 'Disabled'}>
            <Switch size="small" checked={!!enabled} onChange={(e) => onToggle(e.target.checked)} />
          </Tooltip>
        )}
        <Typography variant="body2" fontWeight={600} sx={{ flex: 1 }}>
          {kind}
          {label && <Chip label={label} size="small" variant="outlined" sx={{ ml: 0.5, height: 16, fontSize: '0.6rem' }} />}
        </Typography>
        {extra}
        <Tooltip title="Configure">
          <IconButton size="small" onClick={onConfigure}><SettingsIcon fontSize="small" /></IconButton>
        </Tooltip>
        <Tooltip title="Remove">
          <IconButton size="small" color="error" onClick={onDelete}><DeleteIcon fontSize="small" /></IconButton>
        </Tooltip>
      </Stack>
    </Paper>
  )
}

function SinkPanel() {
  const {
    graph, updateOutput, updateError, openConfigDialog,
    updateOutputEntry, addOutputEntry, removeOutputEntry, convertOutputToList,
  } = useGraphStore()
  const outputs = graph.outputs || []
  const usedKinds = [...outputs.map(o => o.kind), ...(graph.output ? [graph.output.kind] : [])]
  const available = SINK_KINDS.filter(k => !usedKinds.includes(k))
  const [newKind, setNewKind] = useState('')
  const addKind = available.includes(newKind) ? newKind : (available[0] ?? '')
  const replies = !graph.output && outputs.length === 0
  const streamOnly = STREAM_ONLY_SOURCES.includes(graph.input?.kind)

  return (
    <Box>
      <Typography variant="subtitle2" fontWeight={700} gutterBottom>Outputs</Typography>

      {replies && (
        <Typography variant="caption" color={streamOnly ? 'error' : 'text.secondary'} display="block" sx={{ mb: 1 }}>
          {streamOnly
            ? 'The source produces a stream: add an output.'
            : 'No output: the source replies to its caller with the result (request/reply mode).'}
        </Typography>
      )}

      {graph.output && (
        <SinkRow kind={graph.output.kind} label="single"
          onConfigure={() => openConfigDialog('output', graph.output)}
          onDelete={() => updateOutput(null)}
          extra={
            <Tooltip title="Move into the outputs list, where outputs can be enabled and disabled">
              <IconButton size="small" onClick={convertOutputToList}><ListIcon fontSize="small" /></IconButton>
            </Tooltip>
          } />
      )}

      {outputs.map((entry, i) => (
        <SinkRow key={`${entry.kind}-${i}`} kind={entry.kind} enabled={entry.enabled === true}
          onToggle={(on) => updateOutputEntry(i, { ...entry, enabled: on })}
          onConfigure={() => openConfigDialog('outputs', entry, i)}
          onDelete={() => removeOutputEntry(i)} />
      ))}

      {outputs.length > 0 && !outputs.some(o => o.enabled === true) && (
        <Typography variant="caption" color="error" display="block" sx={{ mb: 1 }}>
          Enable at least one output.
        </Typography>
      )}

      {available.length > 0 && (
        <Stack direction="row" spacing={1} sx={{ mb: 1, mt: 1 }}>
          <FormControl size="small" sx={{ flex: 1 }}>
            <InputLabel id="sink-kind-label">Sink Type</InputLabel>
            <Select value={addKind} label="Sink Type" labelId="sink-kind-label" onChange={(e) => setNewKind(e.target.value)}>
              {available.map((k) => <MenuItem key={k} value={k}>{k}</MenuItem>)}
            </Select>
          </FormControl>
          <Button variant="outlined" color="secondary" size="small" startIcon={<AddIcon />}
            onClick={() => addOutputEntry({ kind: addKind, enabled: true, spec: defaultSpec(addKind) })}>
            Add
          </Button>
        </Stack>
      )}

      {outputs.length > 0 && (
        <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 1 }}>
          Every enabled output receives every event. Each kind may appear once.
        </Typography>
      )}

      <Typography variant="caption" color="text.secondary" fontWeight={700} display="block" sx={{ mb: 0.5, mt: 1 }}>
        Available Sinks
      </Typography>
      {SINK_KINDS.map((n) => (
        <Typography key={n} variant="caption" color="text.secondary" display="block" sx={{ mb: 0.25 }}>
          <strong>{n}</strong>: {SINK_DESCRIPTIONS[n]}
        </Typography>
      ))}

      {/* ── Error Sink ─────────────────────────────────────────── */}
      <Typography variant="subtitle2" fontWeight={700} gutterBottom sx={{ mt: 2 }}>Error Sink</Typography>
      <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 1 }}>
        Receives events with status &ge; 400. Default: the application log.
      </Typography>

      {graph.error ? (
        <>
          <FormControl fullWidth size="small" sx={{ mb: 1 }}>
            <InputLabel id="error-sink-kind-label">Error Sink Type</InputLabel>
            <Select value={ERROR_SINK_KINDS.includes(graph.error.kind) ? graph.error.kind : ''} label="Error Sink Type" labelId="error-sink-kind-label"
              onChange={(e) => updateError({ kind: e.target.value, spec: defaultSpec(e.target.value) })}>
              {ERROR_SINK_KINDS.map((k) => <MenuItem key={k} value={k}>{k}</MenuItem>)}
            </Select>
          </FormControl>
          <SinkRow kind={graph.error.kind}
            onConfigure={() => openConfigDialog('error', graph.error)}
            onDelete={() => updateError(null)} />
        </>
      ) : (
        <Button fullWidth variant="outlined" color="warning" size="small"
          startIcon={<AddIcon />}
          onClick={() => updateError({ kind: 'errorlog', spec: {} })}
          sx={{ mb: 2 }}>
          Add Error Sink
        </Button>
      )}
    </Box>
  )
}

export default SinkPanel
