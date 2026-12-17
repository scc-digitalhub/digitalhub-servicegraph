// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package streams

import (
	"context"
	"time"
)

type budgetStartKey struct{}

// WithTimeBudget returns a context whose deadline is timeout from now, and
// which records when that time budget started (see BudgetStart). Sources use
// it for the time an event is given to be processed.
func WithTimeBudget(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	start := time.Now()
	ctx, cancel := context.WithDeadline(parent, start.Add(timeout))
	return context.WithValue(ctx, budgetStartKey{}, start), cancel
}

// BudgetStart returns when the time budget ending at ctx's deadline started,
// as recorded by WithTimeBudget, or the event's origin timestamp (when it
// entered the flow) when ctx records none. It returns the zero time when
// neither is known.
func BudgetStart(ctx context.Context, ev Event) time.Time {
	if ctx != nil {
		if start, ok := ctx.Value(budgetStartKey{}).(time.Time); ok {
			return start
		}
	}
	if ev != nil {
		if origin := ev.GetOrigin(); origin != nil {
			return origin.Timestamp
		}
	}
	return time.Time{}
}
