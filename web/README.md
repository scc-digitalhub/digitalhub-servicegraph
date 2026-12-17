<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Service Graph Designer

A visual web-based editor for creating and configuring DigitalHub Service Graphs.

## Features

- **Visual Graph Editor**: Interactive canvas using React Flow; containers show their children, sinks and the error sink are drawn below the flow
- **Configuration Dialogs**: Forms for every source, sink and node kind, with the settings and defaults of the application
- **Validation as you edit**: The rules the application applies at start-up (`servicegraph --validate`), shown in each dialog and in the toolbar status
- **Multiple outputs**: The `outputs` list, with an enabled switch per sink
- **Import/Export**: Load and save configurations as YAML files
- **YAML Editor**: Edit the configuration as YAML and apply it to the canvas

## Getting Started

### Prerequisites

- Node.js 18+ and npm

### Installation

```bash
cd web
npm install
```

### Development

Start the development server:

```bash
npm run dev
```

The application will be available at http://localhost:3000

### Build

Build for production:

```bash
npm run build
```

The built files will be in the `dist` directory.

### Test

Run the tests of the validation (`src/validate.js`):

```bash
npm test
```

They check that the designer refuses what the application refuses at start-up, and accepts what it accepts. The script bundles `src/validate.js` with esbuild (installed with Vite) into `node_modules/.cache`, then runs `test/` with the test runner built into Node.js. The list of media operations is checked against the Go catalog by a Go test (`go test ./pkg/nodes/media`).

## Usage

### Creating a Service Graph

1. **Configure the input source**
   - Select the source type in the left panel and click "Configure" to set its settings
   - `mjpeg` and `rtsp` produce a stream and need an output: they have no request/reply mode

2. **Add nodes**
   - Click "Add Node" to add a node to the selected container (click a container to select it)
   - Click a node to configure it; use "Add Child Node" on a container, and the arrows to reorder siblings
   - Branches of a switch get a condition: an expression (`when`) or a JSONPath `condition`; a branch without one is the default

3. **Add outputs**
   - Without an output, the source replies to its caller with the result (request/reply mode)
   - Pick a sink type under "Outputs" and click "Add". Every enabled output receives every event; a disabled one can be enabled at run time with `outputs.<kind>.enabled=true`
   - A graph with the legacy single `output` keeps it; the list button moves it into `outputs`

4. **Check the status**
   - The chip in the toolbar says whether the application would accept the graph; click it to list what is missing

5. **Export, import, edit as YAML**
   - "Export" downloads the YAML configuration, "Import" loads one
   - "Edit YAML" shows the configuration; edits are applied with "Apply"
   - A file that is not valid yet is still loaded, so it can be fixed in the designer; only YAML that is not a service graph at all (no `input` or `flow`) is refused

### Available Components

The settings of every component are described in the [main README](../README.md).

| Component | Kinds |
|-----------|-------|
| Input sources | `http`, `websocket`, `mjpeg`, `rtsp` |
| Flow nodes | `sequence`, `ensemble` (merge `concat`, `expr` or `concat_template`), `switch`, `foreach`, `service` |
| Service nodes | `http`, `websocket`, `openinference`, `transform`, `media` |
| Output sinks | `stdout`, `file`, `folder`, `ignore`, `webhook`, `websocket`, `mjpeg` |
| Error sink | `errorlog` (default), or any of the sinks above except `mjpeg` |

Graph-wide: a queue can be set on any node, and the expression cost limit (`expressions.cost_limit`) and the image size limit (`media.max_image_pixels`) in the left panel.

Expressions, templates and JSONPath conditions are checked for presence only: the application compiles them. Media operations are checked by name only (the list is kept in step with the application by a Go test); their order and parameters are checked by the application, which refuses, for example, a `crop` after a `crop` with `boxes`. To check a configuration completely, run `servicegraph --validate <file>`.

## Development

### Project Structure

```
web/
├── src/
│   ├── components/
│   │   ├── GraphCanvas.jsx       # Main graph visualization
│   │   ├── SourcePanel.jsx       # Input source configuration
│   │   ├── SinkPanel.jsx         # Outputs and error sink
│   │   ├── SettingsPanel.jsx     # Graph-wide settings (expressions, images)
│   │   ├── ConfigDialog.jsx      # Configuration modal
│   │   └── forms/
│   │       ├── InputConfigForm.jsx
│   │       ├── OutputConfigForm.jsx
│   │       ├── NodeConfigForm.jsx      # Node type, branch condition, queue, ensemble, foreach
│   │       ├── ServiceConfigForms.jsx  # http, websocket, openinference, transform, media
│   │       ├── ForwardHeadersField.jsx
│   │       ├── KVEditor.jsx
│   │       └── fields.jsx              # Shared form fields
│   ├── store/
│   │   └── graphStore.js         # Zustand state management, component kinds and defaults
│   ├── validate.js               # Validation: the start-up rules of the application
│   ├── App.jsx                   # Main app component
│   ├── App.css                   # App styles
│   ├── main.jsx                  # Entry point
│   └── index.css                 # Global styles
├── test/
│   └── validate.test.mjs         # Tests of the validation (npm test)
├── index.html
├── package.json
└── vite.config.js
```

### Technologies Used

- **React 18**: UI framework
- **React Flow**: Graph visualization library
- **Zustand**: State management
- **Vite**: Build tool and dev server
- **js-yaml**: YAML parsing and serialization
- **Lucide React**: Icon library

## License

SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler  
SPDX-License-Identifier: Apache-2.0
