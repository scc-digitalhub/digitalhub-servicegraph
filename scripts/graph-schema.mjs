#!/usr/bin/env node
// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// graph-schema.mjs — writes the JSON Schema of a graph file, for editors,
// from the catalog of the build-service-graph skill.
//
//   node scripts/graph-schema.mjs           write docs/site/schema/graph.schema.json
//   node scripts/graph-schema.mjs --check   exit 1 when the file is not what the catalog gives
//
// The catalog (skills/build-service-graph/assets/catalog.json) describes every
// kind and setting; the schema says the same in the language editors read
// (draft-07, as the YAML language server takes it). Run it after changing the
// catalog: a test of the designer (web/test/schema.test.mjs) fails while the
// two differ. It needs nothing but Node.

import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
export const catalogPath = join(root, 'skills', 'build-service-graph', 'assets', 'catalog.json')
export const schemaPath = join(root, 'docs', 'site', 'schema', 'graph.schema.json')
const schemaURL = 'https://scc-digitalhub.github.io/digitalhub-servicegraph/schema/graph.schema.json'

// A value written as an environment variable (${NAME} or ${NAME:-default}) is
// replaced before the graph is read: it may stand for a number or a boolean.
const placeholder = { type: 'string', pattern: '\\$\\{[A-Za-z_][A-Za-z0-9_]*(:-[^}]*)?\\}' }

// What the catalog describes in words, and the schema needs as structure.
const message = {
  description: 'A message: role and content, or expr, an expression that gives messages.',
  oneOf: [
    {
      type: 'object',
      required: ['role', 'content'],
      additionalProperties: false,
      properties: {
        role: { type: 'string', description: 'system, user or assistant.' },
        content: {
          description: 'A string, or a list of entries with text (literal text) or expr (an expression).',
          anyOf: [
            { type: 'string' },
            {
              type: 'array',
              items: {
                type: 'object',
                additionalProperties: false,
                minProperties: 1,
                maxProperties: 1,
                properties: { text: { type: 'string' }, expr: { type: 'string' } },
              },
            },
          ],
        },
      },
    },
    { type: 'object', required: ['expr'], additionalProperties: false, properties: { expr: { type: 'string' } } },
  ],
}

/** The schema of a type as the catalog writes it ("int", "list of string" ...). */
function typeSchema(type) {
  if (!type || type === 'any' || type.includes('expression')) return {}
  switch (type) {
    case 'string': return { type: 'string' }
    case 'int': return { type: 'integer' }
    case 'number': return { type: 'number' }
    case 'bool': return { type: 'boolean' }
    case 'object': return { type: 'object' }
    case 'message': return message
  }
  if (type.startsWith('list of ')) return { type: 'array', items: orPlaceholder(typeSchema(type.slice(8))) }
  if (type.startsWith('map of ')) return { type: 'object', additionalProperties: orPlaceholder(typeSchema(type.slice(7))) }
  return {}
}

/** A number or a boolean may be written as a placeholder, in a list as alone. */
function orPlaceholder(schema) {
  return ['integer', 'number', 'boolean'].includes(schema.type) ? { anyOf: [schema, placeholder] } : schema
}

/** A pattern that matches any of the values, in either case. */
function anyCase(values) {
  const letters = (v) => [...v].map((c) => {
    const lower = c.toLowerCase(); const upper = c.toUpperCase()
    return lower === upper ? c.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') : `[${lower}${upper}]`
  }).join('')
  return `^(${values.map(letters).join('|')})$`
}

/** The default of a setting, as the catalog writes it in YAML, when it is a value of the schema. */
function defaultOf(field, schema) {
  if (field.default === undefined) return undefined
  let value
  try { value = JSON.parse(field.default) } catch { value = field.default }
  const type = schema.type
  if (type === 'integer') return Number.isInteger(value) ? value : undefined
  if (type === 'number') return typeof value === 'number' ? value : undefined
  if (type === 'boolean') return typeof value === 'boolean' ? value : undefined
  if (type === 'string') return String(field.default)
  if (type === 'array') return Array.isArray(value) ? value : undefined
  return undefined
}

/** The schema of one setting. */
function settingSchema(field) {
  let schema
  if (field.fields?.length) {
    const object = objectOf(field.fields)
    if (field.type?.startsWith('list')) schema = { type: 'array', items: object }
    else if (field.type?.startsWith('map')) schema = { type: 'object', additionalProperties: object }
    else schema = object
  } else {
    schema = typeSchema(field.type)
  }
  if (field.values?.length) {
    if (schema.type === 'integer' || schema.type === 'number') schema = { ...schema, enum: field.values.map(Number) }
    else if (field.ignore_case) schema = { ...schema, type: 'string', pattern: anyCase(field.values) }
    else schema = { ...schema, enum: field.values }
  }
  const value = defaultOf(field, schema)
  if (['integer', 'number', 'boolean'].includes(schema.type) || field.values?.length) {
    schema = { anyOf: [schema, placeholder] }
  }
  const out = { description: field.doc, ...schema }
  if (value !== undefined) out.default = value
  return out
}

/**
 * The schema of an object whose keys are the settings given.
 *
 * A setting with older names (aliases) is required under any one of them, and
 * refused under two at once. Keys are matched as written: Go's decoding also
 * takes "URL" for "url", but a schema that did so would need a pattern for
 * every key, and a graph is written with the names of the catalog.
 */
function objectOf(fields, { nullable = false } = {}) {
  const properties = {}
  const required = []
  const rules = []
  for (const field of fields) {
    properties[field.name] = settingSchema(field)
    const aliases = field.aliases ?? []
    for (const alias of aliases) {
      properties[alias] = { ...settingSchema(field), description: `Older name of ${field.name}, still read: write ${field.name}.`, deprecated: true }
      rules.push({ not: { type: 'object', required: [field.name, alias] } })
    }
    if (field.required && aliases.length) rules.push({ anyOf: [field.name, ...aliases].map((name) => ({ required: [name] })) })
    else if (field.required) required.push(field.name)
  }
  const schema = { type: nullable ? ['object', 'null'] : 'object', properties, additionalProperties: false }
  if (required.length) schema.required = required
  if (rules.length) schema.allOf = rules
  return schema
}

/** The settings of a media operation, and the list of operations of a media node. */
function mediaOps(operations) {
  const one = {}
  for (const op of operations) {
    one[op.name] = { description: op.doc, ...objectOf(op.params ?? [], { nullable: true }) }
  }
  return {
    type: 'array',
    minItems: 1,
    items: {
      oneOf: [
        { type: 'string', enum: operations.map((op) => op.name), description: 'An operation without parameters.' },
        { type: 'object', minProperties: 1, maxProperties: 1, additionalProperties: false, properties: one },
      ],
    },
  }
}

/** The schema of the spec of a kind. */
function specOf(kind) {
  const spec = { description: kind.doc, ...objectOf(kind.fields, { nullable: true }) }
  for (const op of kind.operations ?? []) {
    if (op.accepts !== undefined && spec.properties.ops) {
      spec.properties.ops = { description: spec.properties.ops.description, ...mediaOps(kind.operations) }
      break
    }
  }
  return spec
}

/** A source, a sink or an entry of outputs: kind, and the spec of that kind. */
function kindChoice(section, kinds, extra = {}) {
  return {
    type: 'object',
    required: ['kind'],
    additionalProperties: false,
    properties: {
      kind: { type: 'string', enum: Object.keys(kinds) },
      spec: { type: ['object', 'null'] },
      ...extra,
    },
    allOf: Object.keys(kinds).map((kind) => ({
      if: { properties: { kind: { const: kind } }, required: ['kind'] },
      then: { properties: { spec: { $ref: `#/definitions/${section}.${kind}` } } },
    })),
  }
}

const docOf = (fields, name) => fields.find((f) => f.name === name)?.doc

/** The schema of a graph file, from the catalog. */
export function graphSchema(catalog) {
  const definitions = {}
  for (const section of ['sources', 'sinks', 'nodes']) {
    for (const [name, kind] of Object.entries(catalog[section])) definitions[`${section}.${name}`] = specOf(kind)
  }
  for (const [name, kind] of Object.entries(catalog.node_types)) {
    if (kind.fields.length) definitions[`node_types.${name}`] = specOf(kind)
  }
  const file = catalog.graph.file
  const node = catalog.graph.node
  const outputEntry = catalog.graph.output

  definitions.source = { description: docOf(file, 'input'), ...kindChoice('sources', catalog.sources) }
  definitions.sink = kindChoice('sinks', catalog.sinks)
  definitions.outputEntry = kindChoice('sinks', catalog.sinks, {
    enabled: settingSchema(outputEntry.find((f) => f.name === 'enabled')),
  })
  definitions.queue = { description: docOf(node, 'queue'), ...objectOf(catalog.graph.queue) }

  const types = Object.keys(catalog.node_types)
  definitions.node = {
    type: 'object',
    required: ['type'],
    additionalProperties: false,
    properties: {
      type: { type: 'string', enum: types, description: docOf(node, 'type') },
      name: { type: 'string', description: docOf(node, 'name') },
      nodes: { type: 'array', items: { $ref: '#/definitions/node' }, description: docOf(node, 'nodes') },
      config: { type: 'object', description: docOf(node, 'config') },
      when: { type: 'string', description: docOf(node, 'when') },
      condition: { type: 'string', description: docOf(node, 'condition') },
      queue: { $ref: '#/definitions/queue' },
    },
    allOf: [
      ...types.map((type) => ({
        if: { properties: { type: { const: type } }, required: ['type'] },
        then: { description: catalog.node_types[type].doc },
      })),
      {
        if: { properties: { type: { const: 'service' } }, required: ['type'] },
        then: {
          required: ['config'],
          properties: {
            config: {
              type: 'object',
              required: ['kind'],
              additionalProperties: false,
              properties: { kind: { type: 'string', enum: Object.keys(catalog.nodes) }, spec: { type: ['object', 'null'] } },
              allOf: Object.keys(catalog.nodes).map((kind) => ({
                if: { properties: { kind: { const: kind } }, required: ['kind'] },
                then: { properties: { spec: { $ref: `#/definitions/nodes.${kind}` } } },
              })),
            },
          },
        },
      },
      ...types.filter((type) => definitions[`node_types.${type}`]).map((type) => ({
        if: { properties: { type: { const: type } }, required: ['type'] },
        then: {
          properties: {
            config: {
              type: 'object',
              additionalProperties: false,
              properties: { spec: { $ref: `#/definitions/node_types.${type}` } },
            },
          },
        },
      })),
    ],
  }

  const properties = {
    input: { $ref: '#/definitions/source' },
    flow: { $ref: '#/definitions/node' },
    output: { description: docOf(file, 'output'), $ref: '#/definitions/sink' },
    outputs: { description: docOf(file, 'outputs'), type: 'array', minItems: 1, items: { $ref: '#/definitions/outputEntry' } },
    error: { description: docOf(file, 'error'), $ref: '#/definitions/sink' },
  }
  for (const field of file) {
    if (!properties[field.name]) properties[field.name] = settingSchema(field)
  }
  return {
    $schema: 'http://json-schema.org/draft-07/schema#',
    $id: schemaURL,
    title: 'Service Graph',
    description: `A graph file of Service Graph. Generated from the catalog of the build-service-graph skill (updated ${catalog.updated}) by scripts/graph-schema.mjs: do not edit by hand.`,
    type: 'object',
    required: file.filter((f) => f.required).map((f) => f.name),
    additionalProperties: false,
    properties,
    definitions,
  }
}

/** The text of the schema file. */
export function schemaText(catalog) {
  return JSON.stringify(graphSchema(catalog), null, 2) + '\n'
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  const text = schemaText(JSON.parse(readFileSync(catalogPath, 'utf8')))
  if (process.argv.includes('--check')) {
    let current = ''
    try { current = readFileSync(schemaPath, 'utf8') } catch { /* missing */ }
    if (current !== text) {
      console.error(`${schemaPath} is not what the catalog gives: run node scripts/graph-schema.mjs`)
      process.exit(1)
    }
  } else {
    mkdirSync(dirname(schemaPath), { recursive: true })
    writeFileSync(schemaPath, text)
    console.log(`wrote ${schemaPath}`)
  }
}
