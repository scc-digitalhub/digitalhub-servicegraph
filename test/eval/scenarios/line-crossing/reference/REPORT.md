<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

The reference result of the scenario `line-crossing`.

**The second task cannot be done by a graph.** Counting the people who crossed the line needs two things a graph does not have: following each person from one frame to the next, and keeping a total. Every frame is an event of its own, and a graph keeps no state between events. The smallest service that would do it takes the detections of each frame, tracks the people across frames, and answers with the running total.

`pipeline.yaml` does the first task and the part of the second that one frame holds: `people`, the number of people in the frame. It has no `entered`.
