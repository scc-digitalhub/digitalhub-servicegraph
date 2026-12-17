// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import { create } from 'zustand'

// Available types based on the Go registries
export const NODE_KINDS       = ['http', 'websocket', 'openinference', 'openai', 'transform', 'media']
export const SOURCE_KINDS     = ['http', 'websocket', 'mjpeg', 'rtsp']
export const SINK_KINDS       = ['stdout', 'file', 'folder', 'ignore', 'webhook', 'websocket', 'mjpeg']
export const ERROR_SINK_KINDS = ['errorlog', 'stdout', 'file', 'folder', 'ignore', 'webhook', 'websocket']
export const NODE_TYPES       = ['sequence', 'ensemble', 'switch', 'foreach', 'service']

// Node types that hold child nodes
export const CONTAINER_TYPES  = ['sequence', 'ensemble', 'switch', 'foreach']

// Sources that only produce a stream: they have no request/reply mode, so the
// graph needs an `output` or `outputs` section.
export const STREAM_ONLY_SOURCES = ['mjpeg', 'rtsp']

export const SOURCE_DESCRIPTIONS = {
  http:      'HTTP server endpoint',
  websocket: 'WebSocket server',
  mjpeg:     'MJPEG stream (stream only)',
  rtsp:      'RTSP stream, video or audio (stream only)',
}

export const SINK_DESCRIPTIONS = {
  stdout:    'Print to console',
  file:      'Write to a single file',
  folder:    'Write one file per event',
  ignore:    'Discard output',
  webhook:   'HTTP webhook',
  websocket: 'WebSocket client',
  mjpeg:     'Serve frames as a live MJPEG stream',
  errorlog:  'Log errors to the application output',
}

// Default specs when a source / sink / service kind is selected
export const SOURCE_DEFAULTS = {
  http:      { port: 8080 },
  websocket: { port: 8080 },
  mjpeg:     { url: 'http://localhost:8081/video' },
  rtsp:      { url: 'rtsp://localhost:8554/stream', media_type: 'video' },
}

export const SINK_DEFAULTS = {
  stdout:    {},
  file:      { file_name: 'output.txt' },
  folder:    { folder_path: './output', filename_pattern: 'event_{counter}.txt' },
  ignore:    {},
  webhook:   { url: 'http://localhost:8081/webhook' },
  websocket: { url: 'ws://localhost:8081/ws', msg_type: 1 },
  mjpeg:     { port: 8091, path: '/stream' },
  errorlog:  {},
}

export const NODE_KIND_DEFAULTS = {
  http:          { url: '', method: 'POST' },
  websocket:     { url: '', msg_type: 1 },
  openinference: { address: '', model_name: '', input_tensor_spec: [], output_tensor_spec: [] },
  openai:        {
    base_url: '${OPENAI_BASE_URL:-http://localhost:11434/v1}', api_key: '${OPENAI_API_KEY:-}', model: '',
    messages: [{ role: 'user', content: [{ expr: 'body' }] }], output: 'text',
  },
  transform:     { expr: 'body' },
  media:         { ops: [] },
}

// Default config of each node type (service nodes: the default kind)
export const NODE_TYPE_DEFAULT_CONFIGS = {
  service:  { kind: 'http', spec: NODE_KIND_DEFAULTS.http },
  ensemble: { spec: { merge_mode: 'concat' } },
  foreach:  { spec: { items: '' } },
}

// Default blank node for the "add node" dialog
export const DEFAULT_NEW_NODE = {
  type: 'service',
  name: '',
  config: { kind: 'http', spec: { url: '', method: 'POST' } },
}

// ── Path helpers ─────────────────────────────────────────────────────────────
// path === null  → the root flow node (graph.flow)
// path === [i]   → graph.flow.nodes[i]
// path === [i,j] → graph.flow.nodes[i].nodes[j]  etc.

export function nodeAt(flow, path) {
  if (path === null) return flow
  let cur = flow
  for (const idx of path) cur = cur?.nodes?.[idx]
  return cur
}

/**
 * Context of the node at `path` within the flow, as validation needs it:
 * the type of its parent, and whether it is part of an ensemble branch or a
 * foreach body (where nothing may drop events).
 */
export function nodeContext(flow, path) {
  if (path === null || !flow) return { parentType: null, insideBranch: false }
  let cur = flow
  let insideBranch = false
  let parentType = null
  for (const idx of path) {
    parentType = cur?.type ?? null
    if (parentType === 'ensemble' || parentType === 'foreach') insideBranch = true
    cur = cur?.nodes?.[idx]
  }
  return { parentType, insideBranch }
}

/** Context for a node about to be added as a child of the node at `parentPath`. */
export function childContext(flow, parentPath) {
  const parent = nodeAt(flow, parentPath)
  const own = nodeContext(flow, parentPath)
  return {
    parentType: parent?.type ?? null,
    insideBranch: own.insideBranch || parent?.type === 'ensemble' || parent?.type === 'foreach',
  }
}

/** Names of all named nodes in the flow, except the node at `excludePath`. */
export function nodeNames(flow, excludePath) {
  const names = []
  const walk = (node, path) => {
    if (!node || typeof node !== 'object') return
    const isExcluded = excludePath !== undefined &&
      JSON.stringify(path) === JSON.stringify(excludePath)
    if (node.name && !isExcluded) names.push(node.name)
    ;(Array.isArray(node.nodes) ? node.nodes : []).forEach((child, i) =>
      walk(child, path === null ? [i] : [...path, i]))
  }
  walk(flow, null)
  return names
}

const initialState = {
  graph: {
    input: {
      kind: 'http',
      spec: { port: 8080 },
    },
    flow: {
      type: 'sequence',
      name: 'root',
      nodes: [],
    },
  },
  selectedNode: null,
  // Incremented when the whole graph is replaced (import, reset)
  graphVersion: 0,

  // Config dialog
  configDialogOpen: false,
  configDialogType: null,   // 'input' | 'output' | 'outputs' | 'error' | 'node' | 'add_node'
  configDialogData: null,
  configDialogPath: null,   // node path (null = root flow), or index into graph.outputs
}

const clone = (v) => JSON.parse(JSON.stringify(v))

/** Set or remove a top-level field of the graph. */
const withField = (graph, key, value) => {
  const g = { ...graph }
  if (value === null || value === undefined) delete g[key]
  else g[key] = value
  return g
}

export const useGraphStore = create((set, get) => ({
  ...clone(initialState),

  // ── Source / sinks ─────────────────────────────────────────────────────────
  updateInput:  (input)  => set((s) => ({ graph: { ...s.graph, input } })),
  updateOutput: (output) => set((s) => ({ graph: withField(s.graph, 'output', output) })),
  updateError:  (error)  => set((s) => ({ graph: withField(s.graph, 'error', error) })),

  /** Replace the outputs list; an empty list removes the section. */
  setOutputs: (outputs) => set((s) => ({
    graph: withField(s.graph, 'outputs', outputs && outputs.length ? outputs : null),
  })),

  /** Replace the outputs entry at `index`. */
  updateOutputEntry: (index, entry) => set((s) => {
    const outputs = [...(s.graph.outputs || [])]
    outputs[index] = entry
    return { graph: { ...s.graph, outputs } }
  }),

  /**
   * Add an entry to the outputs list. A legacy single `output` is ignored by
   * the application when `outputs` exists, so it is moved into the list first.
   */
  addOutputEntry: (entry) => set((s) => {
    const outputs = [...(s.graph.outputs || [])]
    let g = s.graph
    if (g.output) {
      outputs.unshift({ ...g.output, enabled: true })
      g = withField(g, 'output', null)
    }
    outputs.push(entry)
    return { graph: { ...g, outputs } }
  }),

  /** Remove the outputs entry at `index`; removing the last one removes the section. */
  removeOutputEntry: (index) => set((s) => {
    const outputs = (s.graph.outputs || []).filter((_, i) => i !== index)
    return { graph: withField(s.graph, 'outputs', outputs.length ? outputs : null) }
  }),

  /** Move the legacy single `output` into the outputs list. */
  convertOutputToList: () => set((s) => {
    if (!s.graph.output) return s
    const outputs = [{ ...s.graph.output, enabled: true }, ...(s.graph.outputs || [])]
    return { graph: { ...withField(s.graph, 'output', null), outputs } }
  }),

  // ── Graph settings ─────────────────────────────────────────────────────────
  updateExpressions: (expressions) => set((s) => ({
    graph: withField(s.graph, 'expressions',
      expressions && Object.keys(expressions).length ? expressions : null),
  })),
  updateMedia: (media) => set((s) => ({
    graph: withField(s.graph, 'media', media && Object.keys(media).length ? media : null),
  })),

  // ── Node CRUD ──────────────────────────────────────────────────────────────

  /** Replace the node at `path` (null = root) with `node`, keeping its children. */
  updateNode: (path, node) => set((s) => {
    const g = clone(s.graph)
    const current = nodeAt(g.flow, path)
    const next = { ...node }
    // The dialog edits the node itself; its children are edited on the canvas.
    if (Array.isArray(current?.nodes) && current.nodes.length && !next.nodes) next.nodes = current.nodes
    if (path === null) g.flow = next
    else nodeAt(g.flow, path.slice(0, -1)).nodes[path[path.length - 1]] = next
    return { graph: g }
  }),

  /** Add `node` as a child of the node at `parentPath` (null = root). */
  addNode: (node, parentPath) => set((s) => {
    const g = clone(s.graph)
    const parent = nodeAt(g.flow, parentPath)
    if (!parent.nodes) parent.nodes = []
    parent.nodes.push(node)
    return { graph: g }
  }),

  /** Remove the node at `path`. Cannot remove root (path === null). */
  deleteNode: (path) => set((s) => {
    if (path === null) return s
    const g = clone(s.graph)
    const lastIdx = path[path.length - 1]
    const parent = nodeAt(g.flow, path.slice(0, -1))
    parent.nodes.splice(lastIdx, 1)
    return { graph: g }
  }),

  /** Move the node at `path` one position up (-1) or down (+1) among its siblings. */
  moveNode: (path, delta) => set((s) => {
    if (path === null) return s
    const g = clone(s.graph)
    const parent = nodeAt(g.flow, path.slice(0, -1))
    const from = path[path.length - 1]
    const to = from + delta
    if (!parent?.nodes || to < 0 || to >= parent.nodes.length) return s
    const [moved] = parent.nodes.splice(from, 1)
    parent.nodes.splice(to, 0, moved)
    return { graph: g }
  }),

  // ── Config dialog ──────────────────────────────────────────────────────────

  /** Open dialog:
   *  type='input'    → data=inputSpec,    path=undefined
   *  type='output'   → data=outputSpec,   path=undefined  (legacy single output)
   *  type='outputs'  → data=outputEntry,  path=index into graph.outputs
   *  type='error'    → data=errorSpec,    path=undefined
   *  type='node'     → data=nodeObject,   path=null|[...]  (null=root)
   *  type='add_node' → data=newNodeStub,  path=null|[...]  (parent path)
   */
  openConfigDialog: (type, data, path) => set({
    configDialogOpen: true,
    configDialogType: type,
    configDialogData: data,
    configDialogPath: path ?? null,
  }),

  /** Follow the node being edited when it moves among its siblings. */
  setConfigDialogPath: (path) => set({ configDialogPath: path }),

  closeConfigDialog: () => set({
    configDialogOpen: false,
    configDialogType: null,
    configDialogData: null,
    configDialogPath: null,
  }),

  // ── Selection ──────────────────────────────────────────────────────────────
  setSelectedNode: (node) => set({ selectedNode: node }),

  // ── Import / Export ────────────────────────────────────────────────────────
  exportGraph: () => {
    const g = clone(get().graph)
    // Strip empty top-level fields so the exported YAML is clean
    Object.keys(g).forEach(k => {
      if (g[k] === null || g[k] === undefined || (Array.isArray(g[k]) && g[k].length === 0)) delete g[k]
    })
    return g
  },

  importGraph: (graph) => set((s) => ({ graph, graphVersion: s.graphVersion + 1 })),

  // ── Reset ──────────────────────────────────────────────────────────────────
  reset: () => set((s) => ({ ...clone(initialState), graphVersion: s.graphVersion + 1 })),
}))
