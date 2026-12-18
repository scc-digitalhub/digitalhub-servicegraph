<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

Every answer is written by hand, in the form the services give: an embeddings document of the OpenAI API (384 numbers, as all-minilm gives), the answer of a query of Qdrant, and a chat completion. The embeddings answer of `given/samples` is also used for the held-out question: a stand-in answers every call of a node with the same file.
