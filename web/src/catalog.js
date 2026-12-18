// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// catalog.js — the lists of the designer, taken from the catalog of the
// build-service-graph skill (skills/build-service-graph/assets/catalog.json).
//
// The catalog describes the code: every kind, every setting, the values a
// setting accepts, the operations of the media and openai nodes. Tests of
// the Go code keep it in step with the code (see AGENTS.md at the root of the
// repository), so a list taken from it here cannot fall behind. What is the
// designer's own choice, not a fact of the code, is said where it is made.

import catalog from '../../skills/build-service-graph/assets/catalog.json'

export { catalog }

const valuesOf = (fields, name) => fields.find((f) => f.name === name)?.values ?? []

// The keys of a setting table: every name, and the older spellings the
// application still reads.
const settingNames = (kind) => kind.fields.flatMap((f) => [f.name, ...(f.aliases ?? [])])
const settingsOf = (section) =>
  Object.fromEntries(Object.entries(section).map(([name, kind]) => [name, settingNames(kind)]))

// ── Kinds and types ─────────────────────────────────────────────────────────
export const SOURCE_KINDS = Object.keys(catalog.sources)
export const NODE_KINDS = Object.keys(catalog.nodes)
export const NODE_TYPES = Object.keys(catalog.node_types)
export const CONTAINER_TYPES = NODE_TYPES.filter((t) => t !== 'service')
export const ALL_SINK_KINDS = Object.keys(catalog.sinks)

// Sources that only produce a stream: they have no request/reply mode, so the
// graph needs an `output` or `outputs` section.
export const STREAM_ONLY_SOURCES = SOURCE_KINDS.filter((k) => catalog.sources[k].requires_output)

// The designer's choices: errorlog is offered for errors only, and the mjpeg
// sink, which serves pictures as a stream, is not offered for errors. The
// application accepts any sink in either place. stdout comes first, as the
// kind offered when an output is added.
export const SINK_KINDS = ['stdout', ...ALL_SINK_KINDS.filter((k) => k !== 'errorlog' && k !== 'stdout')]
export const ERROR_SINK_KINDS = ALL_SINK_KINDS.filter((k) => k !== 'mjpeg')

// ── Values of settings ──────────────────────────────────────────────────────
export const HTTP_METHODS = valuesOf(catalog.nodes.http.fields, 'method')
export const MERGE_MODES = valuesOf(catalog.node_types.ensemble.fields, 'merge_mode')
export const ERROR_POLICIES = valuesOf(catalog.node_types.ensemble.fields, 'on_error')
export const OVERFLOW_POLICIES = valuesOf(catalog.graph.queue, 'overflow')
export const OPENAI_OUTPUTS = valuesOf(catalog.nodes.openai.fields, 'output')
export const IMAGE_DETAILS = valuesOf(catalog.nodes.openai.fields, 'image_detail')

// ── Operations ──────────────────────────────────────────────────────────────
// The operations of the OpenAI node: the fields a request must have, whether
// the answer has text (output: text), whether that text is written by a model
// and may hold JSON (output: json), where the messages go, and whether the
// answer can be streamed.
export const OPENAI_OPERATIONS = Object.fromEntries(catalog.nodes.openai.operations.map((op) => [op.name, {
  required: op.requires,
  text: op.outputs.includes('text'),
  json: op.outputs.includes('json'),
  ...(op.messages ? { messages: op.messages } : {}),
  ...(op.streams ? { streams: true } : {}),
}]))

export const MEDIA_OPS = catalog.nodes.media.operations.map((op) => op.name)

// ── Known settings ──────────────────────────────────────────────────────────
// The settings of each kind. The application rejects any other key (strict
// decoding, case-insensitive).
export const SPEC_FIELDS = {
  source: settingsOf(catalog.sources),
  sink: settingsOf(catalog.sinks),
  node: {
    ...settingsOf(catalog.nodes),
    ensemble: settingNames(catalog.node_types.ensemble),
    foreach: settingNames(catalog.node_types.foreach),
  },
}

/** The description of a kind: the first part of what the catalog says of it, up to a semicolon. */
export const describeKind = (section, kind) => (catalog[section]?.[kind]?.doc ?? '').split('; ')[0].replace(/\.$/, '')
