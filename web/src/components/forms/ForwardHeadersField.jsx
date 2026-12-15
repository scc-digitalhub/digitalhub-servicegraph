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
 */
function ForwardHeadersField({ spec, setSpec, errors = [] }) {
  const value = spec.forward_headers
  const [listing, setListing] = useState(Array.isArray(value) && value.length > 0)
  const mode = listing || (Array.isArray(value) && value.length > 0)
    ? 'list'
    : (value === undefined ? 'all' : 'none')
  return (<>
    <SelectField label="Forward Caller Headers" value={mode} field="forward_headers" errors={errors}
      hint={mode === 'all' ? 'Includes the caller\'s credentials (Authorization, Cookie, ...)' : undefined}
      options={[
        { value: 'all', label: 'All headers (default)' },
        { value: 'none', label: 'None' },
        { value: 'list', label: 'Only the listed headers' },
      ]}
      onChange={(m) => {
        setListing(m === 'list')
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
