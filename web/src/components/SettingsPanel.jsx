// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import { Box, Typography } from '@mui/material'
import { useGraphStore } from '../store/graphStore'
import { NumField } from './forms/fields'
import { validateExpressions } from '../validate'

/** Graph-wide settings: those of the expressions. */
function SettingsPanel() {
  const { graph, updateExpressions } = useGraphStore()
  const expressions = graph.expressions || {}
  const errors = validateExpressions(expressions).map(e => ({ ...e, field: 'cost_limit' }))

  return (
    <Box>
      <Typography variant="subtitle2" fontWeight={700} gutterBottom>Expressions</Typography>
      <NumField label="Cost Limit" value={expressions.cost_limit} placeholder="1000000"
        field="cost_limit" errors={errors}
        hint="Work one expression may do for one event before it fails (422). Default: 1,000,000"
        onChange={(v) => {
          const next = { ...expressions }
          if (v === undefined) delete next.cost_limit
          else next.cost_limit = v
          updateExpressions(next)
        }} />
    </Box>
  )
}

export default SettingsPanel
