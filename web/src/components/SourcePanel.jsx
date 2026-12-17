// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import {
  Box, Typography, FormControl, InputLabel,
  Select, MenuItem, Button, Paper, Alert,
} from '@mui/material'
import SettingsIcon from '@mui/icons-material/Settings'
import {
  useGraphStore, SOURCE_KINDS, SOURCE_DEFAULTS, SOURCE_DESCRIPTIONS, STREAM_ONLY_SOURCES,
} from '../store/graphStore'

function SourcePanel() {
  const { graph, updateInput, openConfigDialog } = useGraphStore()
  const kind = graph.input?.kind ?? ''
  const hasOutput = !!graph.output || (graph.outputs?.length ?? 0) > 0

  const handleKindChange = (e) => {
    const next = e.target.value
    updateInput({ kind: next, spec: JSON.parse(JSON.stringify(SOURCE_DEFAULTS[next] || {})) })
  }

  return (
    <Box>
      <Typography variant="subtitle2" fontWeight={700} gutterBottom>Input Source</Typography>

      <FormControl fullWidth size="small" sx={{ mb: 2 }}>
        <InputLabel id="source-kind-label">Source Type</InputLabel>
        <Select value={SOURCE_KINDS.includes(kind) ? kind : ''} label="Source Type" labelId="source-kind-label" onChange={handleKindChange}>
          {SOURCE_KINDS.map((k) => <MenuItem key={k} value={k}>{k}</MenuItem>)}
        </Select>
      </FormControl>

      {STREAM_ONLY_SOURCES.includes(kind) && !hasOutput && (
        <Alert severity="warning" sx={{ mb: 2, py: 0 }}>
          <Typography variant="caption">This source has no request/reply mode: add an output.</Typography>
        </Alert>
      )}

      <Paper variant="outlined" sx={{ p: 1, mb: 2, bgcolor: 'grey.50' }}>
        <Typography variant="caption" component="pre"
          sx={{ fontFamily: 'monospace', whiteSpace: 'pre-wrap', m: 0, fontSize: '0.7rem' }}>
          {JSON.stringify(graph.input?.spec ?? {}, null, 2)}
        </Typography>
      </Paper>

      <Button fullWidth variant="outlined" size="small"
        startIcon={<SettingsIcon />}
        onClick={() => openConfigDialog('input', graph.input)}
        sx={{ mb: 2 }}>
        Configure
      </Button>

      <Typography variant="caption" color="text.secondary" fontWeight={700} display="block" sx={{ mb: 0.5 }}>
        Available Sources
      </Typography>
      {SOURCE_KINDS.map((n) => (
        <Typography key={n} variant="caption" color="text.secondary" display="block" sx={{ mb: 0.25 }}>
          <strong>{n}</strong>: {SOURCE_DESCRIPTIONS[n]}
        </Typography>
      ))}
    </Box>
  )
}

export default SourcePanel
