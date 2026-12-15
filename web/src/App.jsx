// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import React, { useState, useEffect, useRef, useMemo } from 'react'
import {
  AppBar, Toolbar, Typography, Box, Button, Chip, Stack,
  Alert, Divider, Popover,
} from '@mui/material'
import UploadFileIcon from '@mui/icons-material/UploadFile'
import DownloadIcon   from '@mui/icons-material/Download'
import CodeIcon       from '@mui/icons-material/Code'
import RestartAltIcon from '@mui/icons-material/RestartAlt'
import RefreshIcon    from '@mui/icons-material/Refresh'
import CheckIcon      from '@mui/icons-material/Check'
import ErrorIcon      from '@mui/icons-material/ErrorOutline'
import WarningIcon    from '@mui/icons-material/WarningAmber'
import CheckCircleIcon from '@mui/icons-material/CheckCircleOutline'
import GraphCanvas from './components/GraphCanvas'
import ConfigDialog from './components/ConfigDialog'
import SourcePanel from './components/SourcePanel'
import SinkPanel from './components/SinkPanel'
import SettingsPanel from './components/SettingsPanel'
import { useGraphStore } from './store/graphStore'
import yaml from 'js-yaml'
import { validateGraph, checkGraphShape, formatIssues } from './validate'
import './App.css'

/**
 * Status of the graph as the application would see it at start-up. The
 * designer lets you work on an incomplete graph; this says what is left.
 */
function ValidationStatus({ issues }) {
  const [anchor, setAnchor] = useState(null)
  const errors = issues.filter(i => i.severity === 'error')
  const warnings = issues.filter(i => i.severity === 'warning')
  const chip = errors.length
    ? { label: `${errors.length} error${errors.length > 1 ? 's' : ''}`, color: 'error', icon: <ErrorIcon /> }
    : warnings.length
      ? { label: `${warnings.length} warning${warnings.length > 1 ? 's' : ''}`, color: 'warning', icon: <WarningIcon /> }
      : { label: 'Valid', color: 'success', icon: <CheckCircleIcon /> }
  return (<>
    <Chip size="small" {...chip} onClick={issues.length ? (e) => setAnchor(e.currentTarget) : undefined}
      sx={{ bgcolor: 'background.paper', fontWeight: 600 }} variant="outlined" />
    <Popover open={!!anchor} anchorEl={anchor} onClose={() => setAnchor(null)}
      anchorOrigin={{ vertical: 'bottom', horizontal: 'right' }}
      transformOrigin={{ vertical: 'top', horizontal: 'right' }}>
      <Box sx={{ p: 1.5, maxWidth: 520, maxHeight: 400, overflowY: 'auto' }}>
        <Typography variant="caption" color="text.secondary" display="block" sx={{ mb: 1 }}>
          The application would refuse to start with the errors below.
        </Typography>
        {issues.map((i, idx) => (
          <Alert key={idx} severity={i.severity} sx={{ py: 0, mb: 0.5 }}>
            <Typography variant="caption">
              {i.path && <strong>{i.path}: </strong>}{i.message}
            </Typography>
          </Alert>
        ))}
      </Box>
    </Popover>
  </>)
}

function App() {
  const { graph, exportGraph, importGraph, reset } = useGraphStore()
  const issues = useMemo(() => validateGraph(graph), [graph])
  const [showYaml, setShowYaml]   = useState(false)
  const [yamlText, setYamlText]   = useState('')
  const [yamlError, setYamlError] = useState(null)
  const [yamlDirty, setYamlDirty] = useState(false)
  const [yamlIssues, setYamlIssues] = useState([])
  const yamlDirtyRef = useRef(false)

  useEffect(() => {
    if (!yamlDirtyRef.current) {
      setYamlText(yaml.dump(graph, { indent: 2 }))
      setYamlError(null)
    }
  }, [graph, showYaml])

  const handleYamlChange = (e) => {
    const text = e.target.value
    setYamlText(text); setYamlDirty(true); yamlDirtyRef.current = true
    try {
      const parsed = yaml.load(text)
      const shape = checkGraphShape(parsed)
      setYamlError(shape.length ? formatIssues(shape) : null)
      setYamlIssues(shape.length ? [] : validateGraph(parsed))
    } catch (err) { setYamlError(err.message); setYamlIssues([]) }
  }

  const handleApply = () => {
    try {
      const parsed = yaml.load(yamlText)
      const shape = checkGraphShape(parsed)
      if (shape.length > 0) {
        setYamlError(formatIssues(shape))
        return
      }
      importGraph(parsed)
      setYamlDirty(false); yamlDirtyRef.current = false; setYamlError(null); setYamlIssues([])
    } catch (err) { setYamlError(err.message) }
  }

  const handleRefresh = () => {
    setYamlText(yaml.dump(graph, { indent: 2 }))
    setYamlDirty(false); yamlDirtyRef.current = false; setYamlError(null); setYamlIssues([])
  }

  const handleExport = () => {
    const yamlStr = yaml.dump(exportGraph(), { indent: 2 })
    const a = Object.assign(document.createElement('a'), {
      href: URL.createObjectURL(new Blob([yamlStr], { type: 'text/yaml' })),
      download: 'service-graph.yaml',
    })
    a.click(); URL.revokeObjectURL(a.href)
  }

  const handleImport = (e) => {
    const file = e.target.files[0]
    if (!file) return
    e.target.value = ''
    const reader = new FileReader()
    reader.onload = (ev) => {
      try {
        const parsed = yaml.load(ev.target.result)
        const shape = checkGraphShape(parsed)
        if (shape.length > 0) {
          alert('Not a service graph:\n' + formatIssues(shape))
          return
        }
        importGraph(parsed)
        setYamlDirty(false); yamlDirtyRef.current = false
      } catch (err) { alert('Error parsing YAML: ' + err.message) }
    }
    reader.readAsText(file)
  }

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', height: '100vh', bgcolor: 'grey.100' }}>
      {/* ── Header ───────────────────────────────────────────────── */}
      <AppBar position="static" color="primary">
        <Toolbar variant="dense" sx={{ gap: 1 }}>
          <Typography variant="h6" sx={{ fontWeight: 700, flexGrow: 1 }}>
            Service Graph Designer
          </Typography>

          <ValidationStatus issues={issues} />

          <Button component="label" variant="outlined" color="inherit" size="small"
            startIcon={<UploadFileIcon fontSize="small" />}>
            Import
            <input type="file" accept=".yaml,.yml" onChange={handleImport} hidden />
          </Button>

          <Button variant="outlined" color="inherit" size="small"
            startIcon={<DownloadIcon fontSize="small" />}
            onClick={handleExport}>
            Export
          </Button>

          <Button
            variant={showYaml ? 'contained' : 'outlined'}
            color="inherit" size="small"
            startIcon={<CodeIcon fontSize="small" />}
            onClick={() => setShowYaml(!showYaml)}
            sx={showYaml ? { bgcolor: 'rgba(255,255,255,0.2)' } : undefined}>
            {showYaml ? 'Hide YAML' : 'Edit YAML'}
          </Button>

          <Button variant="outlined" color="inherit" size="small"
            startIcon={<RestartAltIcon fontSize="small" />}
            onClick={() => { if (window.confirm('Reset the graph?')) reset() }}>
            Reset
          </Button>
        </Toolbar>
      </AppBar>

      {/* ── Body ─────────────────────────────────────────────────── */}
      <Box sx={{ display: 'flex', flex: 1, overflow: 'hidden' }}>
        {/* Left sidebar — source on top, sink on bottom */}
        <Box sx={{ width: 280, flexShrink: 0, bgcolor: 'background.paper', borderRight: 1, borderColor: 'divider', overflowY: 'auto', p: 2, display: 'flex', flexDirection: 'column', gap: 2 }}>
          <SourcePanel />
          <Divider />
          <SinkPanel />
          <Divider />
          <SettingsPanel />
        </Box>

        {/* Main canvas / YAML editor */}
        <Box sx={{ flex: 1, position: 'relative', overflow: 'hidden' }}>
          {showYaml ? (
            <Box sx={{ height: '100%', display: 'flex', flexDirection: 'column', bgcolor: '#1e1e1e' }}>
              {/* YAML toolbar */}
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, px: 1.5, py: 0.75, bgcolor: '#252526', borderBottom: '1px solid #3c3c3c', flexShrink: 0 }}>
                <Typography variant="caption" sx={{ fontWeight: 700, color: '#ccc', letterSpacing: '0.04em' }}>YAML Editor</Typography>
                {yamlDirty && <Chip label="unsaved" size="small" color="warning" variant="outlined" sx={{ height: 18, fontSize: '0.65rem' }} />}
                {yamlError && <Chip label="parse error" size="small" color="error" variant="outlined" sx={{ height: 18, fontSize: '0.65rem' }} />}
                <Stack direction="row" spacing={0.75} sx={{ ml: 'auto' }}>
                  <Button size="small" variant="outlined" color="inherit"
                    startIcon={<RefreshIcon sx={{ fontSize: 14 }} />}
                    onClick={handleRefresh}
                    sx={{ color: '#ccc', borderColor: '#555' }}>
                    Refresh
                  </Button>
                  <Button size="small" variant="contained" color="primary"
                    startIcon={<CheckIcon sx={{ fontSize: 14 }} />}
                    onClick={handleApply}
                    disabled={!!yamlError}>
                    Apply
                  </Button>
                </Stack>
              </Box>

              {yamlError && (
                <Alert severity="error" sx={{ borderRadius: 0, py: 0.5 }}>
                  <Typography variant="caption" sx={{ fontFamily: 'monospace', whiteSpace: 'pre-wrap' }}>{yamlError}</Typography>
                </Alert>
              )}
              {!yamlError && yamlDirty && yamlIssues.length > 0 && (
                <Alert severity={yamlIssues.some(i => i.severity === 'error') ? 'warning' : 'info'} sx={{ borderRadius: 0, py: 0.5 }}>
                  <Typography variant="caption" sx={{ fontFamily: 'monospace', whiteSpace: 'pre-wrap' }}>
                    {'Can be applied; the application would report:\n' + formatIssues(yamlIssues)}
                  </Typography>
                </Alert>
              )}

              <textarea
                value={yamlText}
                onChange={handleYamlChange}
                spellCheck={false} autoCorrect="off" autoCapitalize="off"
                style={{
                  flex: 1, resize: 'none', border: 'none', outline: 'none',
                  background: '#1e1e1e', color: '#d4d4d4',
                  fontFamily: '"Fira Code","Courier New",monospace',
                  fontSize: '0.875rem', lineHeight: 1.6,
                  padding: '1rem 1.25rem', caretColor: '#aeafad',
                }}
              />
            </Box>
          ) : (
            <GraphCanvas />
          )}
        </Box>

      </Box>

      <ConfigDialog />
    </Box>
  )
}

export default App
