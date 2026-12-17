// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React, { useState } from 'react'
import {
  Dialog, DialogTitle, DialogContent, DialogActions,
  Button, IconButton, Typography, Divider, Box, Alert, Tooltip,
} from '@mui/material'
import CloseIcon       from '@mui/icons-material/Close'
import AddIcon         from '@mui/icons-material/Add'
import DeleteIcon      from '@mui/icons-material/Delete'
import ArrowUpwardIcon   from '@mui/icons-material/ArrowUpward'
import ArrowDownwardIcon from '@mui/icons-material/ArrowDownward'
import {
  useGraphStore, DEFAULT_NEW_NODE, CONTAINER_TYPES,
  nodeAt, nodeContext, childContext, nodeNames,
} from '../store/graphStore'
import { validateInput, validateOutput, validateNode } from '../validate'
import InputConfigForm  from './forms/InputConfigForm'
import OutputConfigForm from './forms/OutputConfigForm'
import NodeConfigForm   from './forms/NodeConfigForm'

function ConfigDialog() {
  const {
    graph,
    configDialogOpen, configDialogType, configDialogData, configDialogPath,
    closeConfigDialog, openConfigDialog, setConfigDialogPath,
    updateInput, updateOutput, updateOutputEntry, removeOutputEntry, updateError,
    updateNode, addNode, deleteNode, moveNode,
  } = useGraphStore()

  const [formData, setFormData] = useState(null)
  // Forms keep some UI state of their own: give each new dialog fresh forms.
  const [formKey, setFormKey] = useState(0)
  // The data the form was loaded from. The form is (re)loaded while rendering,
  // not in an effect, so that a dialog never shows, validates or saves the
  // form of the previous one, even for one frame.
  const [loadedFrom, setLoadedFrom] = useState(null)
  if (configDialogData !== loadedFrom) {
    setLoadedFrom(configDialogData)
    setFormData(configDialogData ? JSON.parse(JSON.stringify(configDialogData)) : null)
    setFormKey(k => k + 1)
  }

  if (!configDialogOpen || !formData || configDialogData !== loadedFrom) return null

  const type        = configDialogType
  const isNodeType  = type === 'node' || type === 'add_node'
  const isAddMode   = type === 'add_node'
  const isRootNode  = type === 'node' && configDialogPath === null
  const isContainer = isNodeType && CONTAINER_TYPES.includes(formData.type)
  const isSinkType  = type === 'output' || type === 'outputs' || type === 'error'

  // Where the node sits in the flow: validation and the form depend on it.
  const ctx = !isNodeType ? {} : isAddMode
    ? { ...childContext(graph.flow, configDialogPath), otherNames: nodeNames(graph.flow) }
    : { ...nodeContext(graph.flow, configDialogPath), otherNames: nodeNames(graph.flow, configDialogPath) }

  // Field-level validation errors of the current form
  const formErrors = type === 'input' ? validateInput(formData)
    : isSinkType ? validateOutput(formData)
    : isNodeType ? validateNode(formData, ctx) : []
  const unknownKeys = formErrors.filter(e => e.unknown).map(e => e.unknown)

  const removeUnknown = () => {
    const strip = (spec) => {
      const s = { ...(spec || {}) }
      unknownKeys.forEach(k => delete s[k])
      return s
    }
    if (isNodeType) setFormData({ ...formData, config: { ...(formData.config || {}), spec: strip(formData.config?.spec) } })
    else setFormData({ ...formData, spec: strip(formData.spec) })
  }

  const handleSave = () => {
    if (type === 'input') updateInput(formData)
    else if (type === 'output') updateOutput(formData)
    else if (type === 'outputs') updateOutputEntry(configDialogPath, formData)
    else if (type === 'error') updateError(formData)
    else if (type === 'node') updateNode(configDialogPath, formData)
    else if (type === 'add_node') {
      const clean = JSON.parse(JSON.stringify(formData,
        (_, v) => (v === '' || v === undefined) ? undefined : v))
      addNode(clean, configDialogPath)
    }
    closeConfigDialog()
  }

  const handleDelete = () => {
    if (type === 'outputs') {
      if (window.confirm(`Remove the ${formData.kind} output?`)) { removeOutputEntry(configDialogPath); closeConfigDialog() }
    } else if (window.confirm('Delete this node and its children?')) {
      deleteNode(configDialogPath); closeConfigDialog()
    }
  }

  const handleAddChild = () => {
    openConfigDialog('add_node', JSON.parse(JSON.stringify(DEFAULT_NEW_NODE)), configDialogPath)
  }

  // Siblings of the node being edited, to move it among them.
  const siblings = type === 'node' && !isRootNode
    ? nodeAt(graph.flow, configDialogPath.slice(0, -1))?.nodes?.length ?? 0 : 0
  const position = type === 'node' && !isRootNode ? configDialogPath[configDialogPath.length - 1] : 0
  const handleMove = (delta) => {
    moveNode(configDialogPath, delta)
    setConfigDialogPath([...configDialogPath.slice(0, -1), position + delta])
  }

  const titles = {
    input:    'Configure Input Source',
    output:   'Configure Output Sink',
    outputs:  `Configure Output: ${formData.kind}`,
    error:    'Configure Error Sink',
    node:     isRootNode ? 'Configure Root Flow' : 'Configure Node',
    add_node: ctx.parentType ? `Add Node to ${ctx.parentType}` : 'Add New Node',
  }

  return (
    <Dialog
      open={configDialogOpen}
      onClose={closeConfigDialog}
      maxWidth="sm"
      fullWidth
      PaperProps={{ sx: { borderRadius: 2 } }}
    >
      <DialogTitle sx={{ display: 'flex', alignItems: 'center', pb: 1 }}>
        <Typography variant="subtitle1" sx={{ fontWeight: 700, flex: 1 }}>
          {titles[type] ?? 'Configure'}
        </Typography>
        <IconButton size="small" onClick={closeConfigDialog}><CloseIcon fontSize="small" /></IconButton>
      </DialogTitle>
      <Divider />

      <DialogContent sx={{ pt: 2, pb: 1 }}>
        {type === 'input' && <InputConfigForm  key={formKey} data={formData} onChange={setFormData} errors={formErrors} />}
        {isSinkType       && <OutputConfigForm key={formKey} data={formData} onChange={setFormData} errors={formErrors} entry={type === 'outputs'} />}
        {isNodeType       && <NodeConfigForm   key={formKey} data={formData} onChange={setFormData} isNew={isAddMode} errors={formErrors} ctx={ctx} />}

        {formErrors.length > 0 && (
          <Alert severity="error" sx={{ mt: 1 }}
            action={unknownKeys.length > 0 && (
              <Button color="inherit" size="small" onClick={removeUnknown}>Remove unknown</Button>
            )}>
            <Typography variant="caption" component="div" fontWeight={600}>Fix these to save:</Typography>
            {formErrors.map((e, i) => (
              <Typography key={i} variant="caption" component="div">{e.message}</Typography>
            ))}
          </Alert>
        )}
      </DialogContent>

      <Divider />
      <DialogActions sx={{ px: 2, py: 1.5, gap: 1 }}>
        {/* left-aligned destructive / structural actions */}
        {((type === 'node' && !isRootNode) || type === 'outputs') && (
          <Button variant="outlined" color="error" size="small" startIcon={<DeleteIcon />}
            onClick={handleDelete}>
            {type === 'outputs' ? 'Remove' : 'Delete'}
          </Button>
        )}
        {type === 'node' && !isRootNode && siblings > 1 && (<>
          <Tooltip title="Move before the previous sibling">
            <span>
              <IconButton size="small" disabled={position === 0} onClick={() => handleMove(-1)}>
                <ArrowUpwardIcon fontSize="small" />
              </IconButton>
            </span>
          </Tooltip>
          <Tooltip title="Move after the next sibling">
            <span>
              <IconButton size="small" disabled={position >= siblings - 1} onClick={() => handleMove(1)}>
                <ArrowDownwardIcon fontSize="small" />
              </IconButton>
            </span>
          </Tooltip>
        </>)}
        {type === 'node' && isContainer && (
          <Button variant="outlined" size="small" startIcon={<AddIcon />} onClick={handleAddChild}>
            Add Child Node
          </Button>
        )}

        <Box sx={{ flex: 1 }} />
        <Button variant="text" size="small" onClick={closeConfigDialog}>
          Cancel
        </Button>
        <Button variant="contained" size="small" onClick={handleSave} disabled={formErrors.length > 0}>
          {isAddMode ? 'Add Node' : 'Save'}
        </Button>
      </DialogActions>
    </Dialog>
  )
}

export default ConfigDialog
