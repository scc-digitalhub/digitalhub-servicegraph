// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import {
  Box, Typography, TextField, IconButton, Divider,
} from '@mui/material'
import AddIcon    from '@mui/icons-material/Add'
import DeleteIcon from '@mui/icons-material/Delete'

// Reads the text of a typed value as the application reads key=value
// parameters: a number, a boolean, else text. Only text that a number
// displays as again is a number, so that "0." can be typed on the way to "0.5".
function inferValue(text) {
  const t = String(text).trim()
  if (t !== '' && String(Number(t)) === t) return Number(t)
  if (t === 'true' || t === 'false') return t === 'true'
  return text
}

/**
 * Editor of a map of strings.
 *   typed: values are stored as numbers and booleans when they read as such
 *   hint:  text shown under the entries
 */
function KVEditor({ label, value = {}, onChange, keyPlaceholder = 'key', valuePlaceholder = 'value',
                    typed = false, hint, error }) {
  const entries = Object.entries(value || {})

  const handleKeyChange = (idx, newKey) => {
    const newEntries = entries.map(([k, v], i) => [i === idx ? newKey : k, v])
    onChange(Object.fromEntries(newEntries))
  }

  const handleValueChange = (idx, newValue) => {
    const stored = typed ? inferValue(newValue) : newValue
    const newEntries = entries.map(([k, v], i) => [k, i === idx ? stored : v])
    onChange(Object.fromEntries(newEntries))
  }

  const handleAdd = () => {
    let key = keyPlaceholder, n = 1
    while (Object.prototype.hasOwnProperty.call(value, key)) key = `${keyPlaceholder}${n++}`
    onChange({ ...value, [key]: '' })
  }

  const handleRemove = (idx) => {
    const newEntries = entries.filter((_, i) => i !== idx)
    onChange(Object.fromEntries(newEntries))
  }

  return (
    <Box sx={{ mb: 2 }}>
      <Box sx={{ display: 'flex', alignItems: 'center', mb: 0.5 }}>
        <Typography variant="caption" fontWeight={600} color="text.secondary" sx={{ flex: 1 }}>
          {label}
        </Typography>
        <IconButton size="small" onClick={handleAdd} title="Add entry">
          <AddIcon sx={{ fontSize: 16 }} />
        </IconButton>
      </Box>

      {entries.length === 0 ? (
        <Typography variant="caption" color="text.disabled" sx={{ pl: 0.5 }}>
          No entries — click + to add
        </Typography>
      ) : (
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.75 }}>
          {entries.map(([k, v], idx) => (
            <Box key={idx} sx={{ display: 'flex', alignItems: 'center', gap: 0.75 }}>
              <TextField size="small" value={k} placeholder={keyPlaceholder}
                onChange={(e) => handleKeyChange(idx, e.target.value)}
                sx={{ flex: 1 }} />
              <Typography variant="body2" color="text.disabled">:</Typography>
              <TextField size="small" value={v === null || v === undefined ? '' : String(v)} placeholder={valuePlaceholder}
                onChange={(e) => handleValueChange(idx, e.target.value)}
                sx={{ flex: 1 }} />
              <IconButton size="small" color="error" onClick={() => handleRemove(idx)} title="Remove">
                <DeleteIcon sx={{ fontSize: 14 }} />
              </IconButton>
            </Box>
          ))}
        </Box>
      )}
      {(error || hint) && (
        <Typography variant="caption" color={error ? 'error' : 'text.secondary'} display="block" sx={{ mt: 0.5, pl: 0.5 }}>
          {error || hint}
        </Typography>
      )}
      <Divider sx={{ mt: 1 }} />
    </Box>
  )
}

export default KVEditor

