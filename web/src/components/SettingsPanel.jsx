// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React from 'react'
import { Box, Typography } from '@mui/material'
import { useGraphStore } from '../store/graphStore'
import { NumField } from './forms/fields'
import { validateExpressions, validateMedia } from '../validate'

/** Graph-wide settings: those of the expressions and of the images. */
function SettingsPanel() {
  const { graph, updateExpressions, updateMedia } = useGraphStore()
  const expressions = graph.expressions || {}
  const errors = validateExpressions(expressions).map(e => ({ ...e, field: 'cost_limit' }))
  const media = graph.media || {}
  const mediaErrors = validateMedia(media).map(e => ({ ...e, field: 'max_image_pixels' }))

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
      <Typography variant="subtitle2" fontWeight={700} gutterBottom sx={{ mt: 2 }}>Images</Typography>
      <NumField label="Max Image Pixels" value={media.max_image_pixels} placeholder="25000000"
        field="max_image_pixels" errors={mediaErrors}
        hint="Width × height above which an image is refused (422) instead of decoded. Default: 25,000,000 (a decoded image takes 1 to 8 bytes per pixel)"
        onChange={(v) => {
          const next = { ...media }
          if (v === undefined) delete next.max_image_pixels
          else next.max_image_pixels = v
          updateMedia(next)
        }} />
    </Box>
  )
}

export default SettingsPanel
