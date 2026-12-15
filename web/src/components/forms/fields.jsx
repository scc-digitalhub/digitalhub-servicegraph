// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Shared form fields of the configuration dialogs.
//
// Fields that edit a spec take `setSpec`, made with specSetter: it is called
// as setSpec(key, value) or, to change several settings at once,
// setSpec({ key: value, ... }). An empty value removes the setting.

import React, { useState, useId } from 'react'

/** Returns setSpec for the spec `spec`, reporting the new spec to `onSpec`. */
export function specSetter(spec, onSpec) {
  return (keyOrUpdates, value) => {
    const updates = typeof keyOrUpdates === 'string' ? { [keyOrUpdates]: value } : keyOrUpdates
    const next = { ...(spec || {}) }
    Object.entries(updates).forEach(([k, v]) => {
      if (v === '' || v === null || v === undefined) delete next[k]
      else next[k] = v
    })
    onSpec(next)
  }
}
import {
  Box, TextField, Select, MenuItem, FormControl, InputLabel, FormHelperText,
  Divider, Typography,
} from '@mui/material'

/** Error state and helper text of a field: the first error for it, else the hint. */
export function fieldState(errors, field, hint) {
  const e = errors.find(e => e.field === field)
  return { error: !!e, helperText: e ? e.message : hint }
}

/** Parses the text of an integer field: '' → undefined, digits → number, anything else kept as text. */
function parseIntText(text) {
  const t = text.trim()
  if (t === '') return undefined
  if (/^-?\d+$/.test(t)) return parseInt(t, 10)
  return text
}

/**
 * Integer field. Text that is not a number (a ${VAR} placeholder, or a
 * number being typed) is kept as it is and reported by validation.
 */
export function NumField({ label, value, onChange, placeholder, hint, errors = [], field, required }) {
  return (
    <TextField label={label} size="small" fullWidth required={required}
      value={value ?? ''} placeholder={placeholder}
      inputProps={{ inputMode: 'numeric' }}
      {...fieldState(errors, field, hint)}
      onChange={(e) => onChange(parseIntText(e.target.value))}
      sx={{ mb: 2 }} />
  )
}

export function TextInput({ label, value, onChange, placeholder, hint, errors = [], field, required }) {
  return (
    <TextField label={label} size="small" fullWidth required={required}
      value={value ?? ''} placeholder={placeholder}
      {...fieldState(errors, field, hint)}
      onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}
      sx={{ mb: 2 }} />
  )
}

/** Multi-line monospace field for expressions and templates. */
export function CodeField({ label, value, onChange, placeholder, hint, errors = [], field, required, rows = 3 }) {
  return (
    <TextField label={label} size="small" fullWidth multiline minRows={rows} required={required}
      value={value ?? ''} placeholder={placeholder}
      {...fieldState(errors, field, hint)}
      InputProps={{ sx: { fontFamily: '"Fira Code","Courier New",monospace', fontSize: '0.8rem' } }}
      onChange={(e) => onChange(e.target.value === '' ? undefined : e.target.value)}
      sx={{ mb: 2 }} />
  )
}

export function SelectField({ label, value, options, onChange, hint, errors = [], field, required }) {
  const { error, helperText } = fieldState(errors, field, hint)
  const id = useId()
  return (
    <FormControl fullWidth size="small" sx={{ mb: 2 }} error={error} required={required}>
      <InputLabel id={id}>{label}</InputLabel>
      <Select value={value} label={label} labelId={id} onChange={(e) => onChange(e.target.value)}>
        {options.map(o => (
          <MenuItem key={String(o.value)} value={o.value}>{o.label ?? String(o.value)}</MenuItem>
        ))}
      </Select>
      {helperText && <FormHelperText>{helperText}</FormHelperText>}
    </FormControl>
  )
}

/**
 * Comma-separated list. The text is kept while it is typed, so that a
 * trailing comma does not disappear; the list is what is stored.
 *   numeric: items are integers (e.g. status codes)
 *   emptyAs: what an empty text stores (undefined: remove the setting)
 */
export function ListField({ label, value, onChange, placeholder, hint, errors = [], field, numeric = false, emptyAs }) {
  const format = (v) => (Array.isArray(v) ? v.join(', ') : '')
  const [text, setText] = useState(format(value))
  const [last, setLast] = useState(value)
  // Follow changes made elsewhere (another field, a reset).
  if (JSON.stringify(last) !== JSON.stringify(value)) {
    setLast(value)
    const parsed = parse(text)
    if (JSON.stringify(parsed) !== JSON.stringify(value ?? emptyAs)) setText(format(value))
  }
  function parse(t) {
    const items = t.split(',').map(s => s.trim()).filter(Boolean)
    if (!items.length) return emptyAs
    return numeric ? items.map(s => (/^\d+$/.test(s) ? parseInt(s, 10) : s)) : items
  }
  return (
    <TextField label={label} size="small" fullWidth
      value={text} placeholder={placeholder}
      {...fieldState(errors, field, hint)}
      onChange={(e) => {
        setText(e.target.value)
        const parsed = parse(e.target.value)
        setLast(parsed)
        onChange(parsed)
      }}
      sx={{ mb: 2 }} />
  )
}

export function Section({ title }) {
  return (
    <Divider sx={{ mb: 2, mt: 1 }}>
      <Typography variant="caption" color="text.secondary">{title}</Typography>
    </Divider>
  )
}

export function Hint({ children }) {
  return (
    <Typography variant="body2" color="text.secondary" sx={{ mb: 2 }}>
      {children}
    </Typography>
  )
}

/** Retry settings shared by the HTTP node, OpenInference node and sinks. */
export function RetryFields({ spec, setSpec, errors, statusCodes = false, unlimited = false,
                              backoffHint = 'Initial back-off; doubles each attempt. Default: 100 ms' }) {
  return (<>
    <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
      <NumField label="Max Retries" value={spec.max_retries} placeholder="0"
        field="max_retries" errors={errors}
        hint={unlimited ? '0: none, -1: unlimited' : 'Default: 0'}
        onChange={(v) => setSpec('max_retries', v)} />
      <NumField label="Retry Backoff (ms)" value={spec.retry_backoff_ms}
        field="retry_backoff_ms" errors={errors} hint={backoffHint}
        onChange={(v) => setSpec('retry_backoff_ms', v)} />
    </Box>
    {statusCodes && (
      <ListField label="Retry On (status codes)" value={spec.retry_on} numeric
        placeholder="500, 502, 503, 504" field="retry_on" errors={errors}
        hint="Response statuses that are retried. Default: 500, 502, 503, 504"
        onChange={(v) => setSpec('retry_on', v)} />
    )}
  </>)
}

/** Circuit breaker of the HTTP and OpenInference nodes. */
export function BreakerFields({ spec, setSpec, errors }) {
  const cb = spec.circuit_breaker
  return (<>
    <NumField label="Circuit Breaker: Failure Threshold" value={cb?.failure_threshold}
      placeholder="no circuit breaker" field="circuit_breaker" errors={errors}
      hint="Consecutive failed calls after which the service is no longer called. Blank: no circuit breaker."
      onChange={(v) => setSpec('circuit_breaker', v === undefined ? undefined : { ...(cb || {}), failure_threshold: v })} />
    {cb && (
      <NumField label="Circuit Breaker: Reset Timeout (s)" value={cb.reset_timeout} placeholder="30"
        hint="Seconds before one trial call is let through. Default: 30 s"
        onChange={(v) => {
          const next = { ...cb }
          if (v === undefined) delete next.reset_timeout
          else next.reset_timeout = v
          setSpec('circuit_breaker', next)
        }} />
    )}
  </>)
}

/**
 * Mapping of one direction of a service node: none, a Go template or an
 * expression. Exactly one of `<direction>_template` and `<direction>_expr`
 * may be set.
 */
export function MappingField({ direction, spec, setSpec, errors, label, templateHint, exprHint, exprPlaceholder }) {
  const tKey = `${direction}_template`
  const eKey = `${direction}_expr`
  const [mode, setMode] = useState(spec[eKey] ? 'expr' : spec[tKey] ? 'template' : 'none')
  const both = spec[eKey] && spec[tKey]
  return (<>
    <SelectField label={label} value={both ? 'expr' : mode} field={eKey} errors={errors}
      options={[
        { value: 'none', label: 'None — pass the body unchanged' },
        { value: 'expr', label: 'Expression (CEL)' },
        { value: 'template', label: 'Go template' },
      ]}
      onChange={(m) => {
        setMode(m)
        // Keep only the setting of the chosen mode (one update: setSpec
        // works on the spec as it was rendered).
        setSpec({
          [tKey]: m === 'template' ? spec[tKey] : undefined,
          [eKey]: m === 'expr' ? spec[eKey] : undefined,
        })
      }} />
    {(mode === 'expr' || both) && (
      <CodeField label={`${label}: Expression`} value={spec[eKey]} field={eKey} errors={[]}
        placeholder={exprPlaceholder} hint={exprHint}
        onChange={(v) => setSpec(eKey, v)} />
    )}
    {(mode === 'template' || both) && (
      <CodeField label={`${label}: Template`} value={spec[tKey]}
        placeholder="Go text/template" hint={templateHint}
        onChange={(v) => setSpec(tKey, v)} />
    )}
  </>)
}
