// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React, { useState, useId } from 'react'
import { Box, Select, MenuItem, FormControl, InputLabel, Typography } from '@mui/material'
import {
  NumField, TextInput, CodeField, SelectField, Section, Hint, specSetter,
} from './fields'
import { HTTPForm, WSForm, OIForm, OpenAIForm, TransformForm, MediaForm } from './ServiceConfigForms'
import { NODE_KINDS, NODE_KIND_DEFAULTS, NODE_TYPE_DEFAULT_CONFIGS } from '../../store/graphStore'

const NODE_TYPE_OPTIONS = [
  { value: 'service',  desc: 'Calls a service or processes the event (HTTP, WebSocket, OpenInference, OpenAI, transform, media)' },
  { value: 'sequence', desc: 'Runs child nodes one after another' },
  { value: 'ensemble', desc: 'Runs child nodes in parallel and merges their outputs' },
  { value: 'switch',   desc: 'Routes each event to the first child whose condition matches' },
  { value: 'foreach',  desc: 'Runs its child nodes on every element of a list and gathers the results' },
]

const KIND_DESCRIPTIONS = {
  http:          'HTTP call',
  websocket:     'WebSocket session',
  openinference: 'Open Inference Protocol v2 model (Triton, KServe)',
  openai:        'OpenAI-compatible API (vLLM, Ollama, KubeAI, hosted)',
  transform:     'Rewrite the event with expressions',
  media:         'Image and audio operations',
}

const clone = (v) => JSON.parse(JSON.stringify(v))

/**
 * Node configuration.
 *   ctx: { parentType, insideBranch } of the node (see nodeContext in the store)
 */
function NodeConfigForm({ data, onChange, isNew = false, errors = [], ctx = {} }) {
  const { parentType = null, insideBranch = false } = ctx
  const typeLabelId = useId()
  const set = (key, value) => {
    const u = { ...data }
    if (value === '' || value === undefined || value === null) delete u[key]
    else u[key] = value
    onChange(u)
  }
  const spec = data.config?.spec || {}
  const setSpec = specSetter(spec, (s) => onChange({ ...data, config: { ...(data.config || {}), spec: s } }))

  // Branch condition: default branch, JSONPath condition or CEL expression.
  const [condMode, setCondMode] = useState(data.when ? 'when' : data.condition ? 'condition' : 'default')
  const showCondition = parentType === 'switch' || data.condition || data.when

  const handleTypeChange = (type) => {
    const next = { type }
    ;['name', 'condition', 'when', 'queue'].forEach(k => { if (data[k] !== undefined) next[k] = data[k] })
    if (NODE_TYPE_DEFAULT_CONFIGS[type]) next.config = clone(NODE_TYPE_DEFAULT_CONFIGS[type])
    if (type !== 'service') next.nodes = data.nodes || []
    onChange(next)
  }

  const handleKindChange = (kind) => {
    onChange({ ...data, config: { kind, spec: clone(NODE_KIND_DEFAULTS[kind] || {}) } })
  }

  // ── Ensemble ──────────────────────────────────────────────────────────
  const renderEnsemble = () => {
    // The application lowercases the merge mode: a graph written with EXPR
    // shows the expression field too.
    const mode = (typeof spec.merge_mode === 'string' ? spec.merge_mode.toLowerCase() : spec.merge_mode) || 'concat'
    return (<>
      <SelectField label="Merge Mode" value={mode} field="merge_mode" errors={errors}
        options={[
          { value: 'concat', label: 'concat — the branch outputs as an array' },
          { value: 'expr', label: 'expr — an expression over the branch results' },
          { value: 'concat_template', label: 'concat_template — a Go template' },
        ]}
        onChange={(v) => setSpec({ merge_mode: v,
          template: v === 'concat_template' ? spec.template : undefined,
          expr: v === 'expr' ? spec.expr : undefined })} />
      {mode === 'expr' && (
        <CodeField label="Merge Expression" required value={spec.expr} field="expr" errors={errors} rows={4}
          placeholder={'{"labels": results.map(r, r.label), "mean_score": avg(results.map(r, r.score))}'}
          hint="results: the bodies of the branch results, in branch order"
          onChange={(v) => setSpec('expr', v)} />
      )}
      {mode === 'concat_template' && (
        <CodeField label="Template" required value={spec.template} field="template" errors={errors} rows={4}
          placeholder="Go text/template. Receives a slice of maps, one per branch."
          onChange={(v) => setSpec('template', v)} />
      )}
      <SelectField label="On Branch Error" value={spec.on_error || 'fail_fast'} field="on_error" errors={errors}
        options={[
          { value: 'fail_fast', label: 'fail_fast — a failed branch fails the ensemble' },
          { value: 'partial', label: 'partial — merge the branches that succeeded' },
        ]}
        onChange={(v) => setSpec('on_error', v === 'fail_fast' ? undefined : v)} />
      <Box sx={{ display: 'grid', gridTemplateColumns: '1fr 1fr', columnGap: 1 }}>
        <NumField label="Join Timeout (ms)" value={spec.join_timeout_ms} placeholder="0"
          field="join_timeout_ms" errors={errors} hint="Wait for all branches of an event. 0: no limit"
          onChange={(v) => setSpec('join_timeout_ms', v)} />
        <NumField label="Max Pending" value={spec.max_pending} placeholder="1024"
          field="max_pending" errors={errors} hint="Events waiting for branches. Default: 1024"
          onChange={(v) => setSpec('max_pending', v)} />
      </Box>
      <Hint>An ensemble needs at least two branches (child nodes).</Hint>
    </>)
  }

  // ── Foreach ───────────────────────────────────────────────────────────
  const renderForEach = () => (<>
    <TextInput label="Items" required value={spec.items} field="items" errors={errors}
      placeholder="parts.crops"
      hint="Expression giving the list: images (parts.crops) or values (body.detections)"
      onChange={(v) => setSpec('items', v)} />
    <SelectField label="On Element Error" value={spec.on_error || 'fail_fast'} field="on_error" errors={errors}
      options={[
        { value: 'fail_fast', label: 'fail_fast — a failed element fails the event' },
        { value: 'partial', label: 'partial — failed elements are null in the list' },
      ]}
      onChange={(v) => setSpec('on_error', v === 'fail_fast' ? undefined : v)} />
    <NumField label="Max Items" value={spec.max_items} placeholder="1024"
      field="max_items" errors={errors} hint="Largest list of one event. Default: 1024"
      onChange={(v) => setSpec('max_items', v)} />
    <Hint>
      The child nodes run in sequence on every element, which is their body; parts.foreach.index
      and parts.foreach.count say where it stands. The node emits one event with the list of results.
    </Hint>
  </>)

  const nodeType = data.type || 'service'
  const kind = data.config?.kind || 'http'

  return (
    <Box>
      {isNew && (
        <FormControl fullWidth size="small" sx={{ mb: 3 }}>
          <InputLabel id={typeLabelId}>Node Type *</InputLabel>
          <Select value={nodeType} label="Node Type *" labelId={typeLabelId}
            onChange={(e) => handleTypeChange(e.target.value)}>
            {NODE_TYPE_OPTIONS.map(({ value, desc }) => (
              <MenuItem key={value} value={value}>
                <Box>
                  <Typography variant="body2" fontWeight={600}>{value}</Typography>
                  <Typography variant="caption" color="text.secondary">{desc}</Typography>
                </Box>
              </MenuItem>
            ))}
          </Select>
        </FormControl>
      )}

      <TextInput label="Name" value={data.name} placeholder="optional node name"
        field="name" errors={errors}
        hint={data.name
          ? `Unique in the graph. Override settings at run time with ${data.name}.<setting>=value`
          : 'Unique in the graph; names the node in logs, metrics and run-time parameters'}
        onChange={(v) => set('name', v)} />

      {showCondition && (<>
        <Section title="Switch Branch" />
        <SelectField label="Branch Condition" value={condMode} field="when" errors={errors}
          options={[
            { value: 'default', label: 'None — the default branch (at most one per switch)' },
            { value: 'when', label: 'Expression (CEL) over the whole event' },
            { value: 'condition', label: 'JSONPath over the JSON body' },
          ]}
          onChange={(m) => {
            setCondMode(m)
            const u = { ...data }
            if (m !== 'condition') delete u.condition
            if (m !== 'when') delete u.when
            onChange(u)
          }} />
        {condMode === 'when' && (
          <TextInput label="When" value={data.when} placeholder={'has(body.kind) && body.kind == "cat"'}
            hint="Must produce a boolean. An expression that fails makes the event an error (422)"
            onChange={(v) => set('when', v)} />
        )}
        {condMode === 'condition' && (
          <TextInput label="Condition" value={data.condition} placeholder={'$.kind == "cat"'}
            hint="Does not match when the body is not JSON"
            onChange={(v) => set('condition', v)} />
        )}
      </>)}

      <Section title="Queue" />
      <NumField label="Queue Size" value={data.queue?.size} placeholder="no queue"
        hint="Events that may wait in front of this node. Blank: no queue (the upstream waits for the node)."
        field="queue" errors={errors}
        onChange={(size) => set('queue', size === undefined ? undefined : { ...(data.queue || {}), size })} />
      {data.queue && (
        <SelectField label="When The Queue Is Full" value={data.queue.overflow || 'block'}
          hint={insideBranch ? 'Inside an ensemble branch or a foreach a queue cannot drop events' : undefined}
          options={[
            { value: 'block', label: 'block — the upstream waits, nothing is lost' },
            ...(insideBranch && !['drop_oldest', 'drop_newest'].includes(data.queue.overflow) ? [] : [
              { value: 'drop_oldest', label: 'drop_oldest — keep the latest events (live streams)' },
              { value: 'drop_newest', label: 'drop_newest — discard arriving events' },
            ]),
          ]}
          onChange={(v) => set('queue', { size: data.queue.size, ...(v === 'block' ? {} : { overflow: v }) })} />
      )}

      {nodeType === 'service' && (<>
        <Section title="Service Config" />
        <SelectField label="Service Kind" required value={kind} field="kind" errors={errors}
          options={NODE_KINDS.map(k => ({ value: k, label: `${k} — ${KIND_DESCRIPTIONS[k]}` }))}
          onChange={handleKindChange} />
        {kind === 'http'          && <HTTPForm      spec={spec} setSpec={setSpec} errors={errors} />}
        {kind === 'websocket'     && <WSForm        spec={spec} setSpec={setSpec} errors={errors} />}
        {kind === 'openinference' && <OIForm        spec={spec} setSpec={setSpec} errors={errors} />}
        {kind === 'openai'        && <OpenAIForm    spec={spec} setSpec={setSpec} errors={errors} />}
        {kind === 'transform'     && <TransformForm spec={spec} setSpec={setSpec} errors={errors} />}
        {kind === 'media'         && <MediaForm     spec={spec} setSpec={setSpec} errors={errors} />}
      </>)}

      {nodeType === 'ensemble' && (<>
        <Section title="Ensemble Config" />
        {renderEnsemble()}
      </>)}

      {nodeType === 'foreach' && (<>
        <Section title="Foreach Config" />
        {renderForEach()}
      </>)}

      {(nodeType === 'sequence' || nodeType === 'switch') && (
        <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
          {nodeType === 'sequence'
            ? 'Child nodes are executed one after another. Use "Add Child Node" to add them.'
            : 'Routes each event to the first branch whose condition matches; a branch without a condition is the default. Without a default, unmatched events become errors (422). A switch needs at least two branches: use "Add Child Node" to add them.'}
        </Typography>
      )}
    </Box>
  )
}

export default NodeConfigForm
