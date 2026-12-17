// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React, { useState } from 'react'
import { SelectField, ListField } from './fields'

/**
 * forward_headers of the HTTP node and the webhook sink. It has three
 * states: not specified (all headers), an empty list (none) and a list of
 * names. "Listing" is kept as UI state so the names field stays visible
 * while its content is empty.
 *
 * With defaultNone (the OpenAI node), not specified means none, and all is
 * the list ["*"].
 */
function ForwardHeadersField({ spec, setSpec, errors = [], defaultNone = false }) {
  const value = spec.forward_headers
  const [listing, setListing] = useState(Array.isArray(value) && value.length > 0 && !(defaultNone && value.length === 1 && value[0] === '*'))
  const isStar = Array.isArray(value) && value.length === 1 && value[0] === '*'
  let mode
  if (defaultNone) {
    mode = listing ? 'list' : isStar ? 'all' : (Array.isArray(value) && value.length > 0 ? 'list' : 'none')
  } else {
    mode = listing || (Array.isArray(value) && value.length > 0)
      ? 'list'
      : (value === undefined ? 'all' : 'none')
  }
  const options = defaultNone
    ? [
        { value: 'none', label: 'None (default)' },
        { value: 'list', label: 'Only the listed headers' },
        { value: 'all', label: 'All headers' },
      ]
    : [
        { value: 'all', label: 'All headers (default)' },
        { value: 'none', label: 'None' },
        { value: 'list', label: 'Only the listed headers' },
      ]
  return (<>
    <SelectField label="Forward Caller Headers" value={mode} field="forward_headers" errors={errors}
      hint={mode === 'all' ? 'Includes the caller\'s credentials (Authorization, Cookie, ...)' : undefined}
      options={options}
      onChange={(m) => {
        setListing(m === 'list')
        if (defaultNone) {
          if (m === 'none') setSpec('forward_headers', undefined)
          else if (m === 'all') setSpec('forward_headers', ['*'])
          else if (value === undefined || isStar) setSpec('forward_headers', [])
          return
        }
        if (m === 'all') setSpec('forward_headers', undefined)
        else if (m === 'none') setSpec('forward_headers', [])
        else if (value === undefined) setSpec('forward_headers', [])
      }} />
    {mode === 'list' && (
      <ListField label="Headers to Forward" value={value} emptyAs={[]}
        placeholder="X-Tenant, Accept"
        hint="Comma-separated, case-insensitive; * for all. An empty list forwards none."
        onChange={(v) => setSpec('forward_headers', v)} />
    )}
  </>)
}

export default ForwardHeadersField
