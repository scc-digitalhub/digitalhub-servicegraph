<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

The reference result of the scenario `short-summary`.

**The second task cannot be done by a graph.** Summarizing again until the summary is 30 words or fewer is a loop whose number of turns depends on what the model answers, and a graph has no loop. `pipeline.yaml` asks the model once, for a summary of 30 words or fewer; whether it keeps to that is not checked. A fixed number of passes, or a small service that repeats the call until the summary is short enough, would do it.
