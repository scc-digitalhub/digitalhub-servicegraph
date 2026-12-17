// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"sync"
	"time"
)

// tokenLimit is the budget of tokens of a node: the tokens its service
// reported (input and output) in the last minute, against a limit. It is
// shared by all the flows of the node. A nil limit allows everything.
//
// The tokens of a call are known only when it ends, so the limit is checked
// before each call against what ended calls used: calls in flight together
// may go beyond it by their own tokens.
type tokenLimit struct {
	mu     sync.Mutex
	limit  int64
	window time.Duration
	used   []spent // in the order they were spent
	now    func() time.Time
}

type spent struct {
	at     time.Time
	tokens int64
}

func newTokenLimit(limit int64) *tokenLimit {
	if limit <= 0 {
		return nil
	}
	return &tokenLimit{limit: limit, window: time.Minute, now: time.Now}
}

// allow reports whether a call may be made now; when it may not, wait is
// the time until enough of the tokens of the last minute expire to let one
// through.
func (l *tokenLimit) allow() (wait time.Duration, ok bool) {
	if l == nil {
		return 0, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	total := int64(0)
	for _, s := range l.used {
		total += s.tokens
	}
	if total < l.limit {
		return 0, true
	}
	for _, s := range l.used {
		total -= s.tokens
		if total < l.limit {
			return s.at.Add(l.window).Sub(now), false
		}
	}
	return l.window, false
}

// add counts the tokens of a call that ended.
func (l *tokenLimit) add(tokens int64) {
	if l == nil || tokens <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	l.used = append(l.used, spent{at: now, tokens: tokens})
}

// expire forgets the tokens spent more than a window ago.
func (l *tokenLimit) expire(now time.Time) {
	keep := 0
	for keep < len(l.used) && now.Sub(l.used[keep].at) >= l.window {
		keep++
	}
	l.used = l.used[keep:]
}
