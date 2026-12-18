// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"fmt"
	"io"
	"strings"
)

// WriteReport writes what happened in a dry run, as text: the input, whether
// the run passed, the trace of the input through the nodes with what the
// stand-ins received and answered, and the result.
func WriteReport(w io.Writer, report *Report) {
	fmt.Fprintf(w, "input: %s\n", report.Input)
	switch {
	case report.Passed:
		fmt.Fprintln(w, "dry run: passed")
	case report.FailedAt != "":
		fmt.Fprintf(w, "dry run: FAILED at node %q\n", report.FailedAt)
	default:
		fmt.Fprintln(w, "dry run: FAILED")
	}
	writeSteps(w, report.Steps)
	if report.Events > 1 || report.Results > 1 {
		fmt.Fprintf(w, "  events:  %d in, %d result(s), of which %d error(s)\n", report.Events, report.Results, report.Errors)
	}
	if report.Result != "" && !strings.HasPrefix(report.Result, "error ") {
		fmt.Fprintf(w, "  result:  %s\n", report.Result)
		if report.Body != "" {
			for _, line := range strings.Split(strings.TrimRight(report.Body, "\n"), "\n") {
				fmt.Fprintf(w, "           %s\n", line)
			}
		}
	}
	if report.Failure != "" {
		fmt.Fprintf(w, "  failure: %s\n", report.Failure)
	}
	for _, note := range report.Notes {
		fmt.Fprintf(w, "  note:    %s\n", note)
	}
}

func writeSteps(w io.Writer, steps []Step) {
	width := 0
	for _, step := range steps {
		width = max(width, len(step.Node))
	}
	pad := strings.Repeat(" ", width)
	for _, step := range steps {
		out := step.Out
		if out == step.In {
			out = "same"
		}
		line := fmt.Sprintf("  %-*s  %s  ->  %s", width, step.Node, step.In, out)
		if step.Count > 1 {
			line += fmt.Sprintf("  (%d events; the first is shown)", step.Count)
		}
		fmt.Fprintln(w, line)
		for _, note := range step.StandIn {
			fmt.Fprintf(w, "  %s  stand-in: %s\n", pad, note)
		}
		if step.Error != "" {
			fmt.Fprintf(w, "  %s  error: %s\n", pad, step.Error)
		}
	}
}
