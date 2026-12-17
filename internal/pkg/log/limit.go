package log

import (
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Limiter lets one line per interval through at its level (WARN / ERROR) and writes the others at DEBUG, for lines that
// a dependency outage or a flood of requests could repeat without bound. The next line written at the full level says
// how many lines were held back.
type Limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
	held     int
	now      func() time.Time
}

// NewLimiter returns a Limiter that writes at most one line per interval at the full level.
func NewLimiter(interval time.Duration) *Limiter {
	return &Limiter{interval: interval, now: time.Now}
}

// allow reports whether a line may be written at the full level now and how many lines were held back before it.
func (l *Limiter) allow() (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Before(l.next) {
		l.held++
		return false, 0
	}
	held := l.held
	l.held = 0
	l.next = now.Add(l.interval)
	return true, held
}

// Warnf writes the line at WARN when the limiter allows it, otherwise at DEBUG.
func (l *Limiter) Warnf(template string, args ...interface{}) {
	l.write((*zap.SugaredLogger).Warnf, template, args...)
}

// Errorf writes the line at ERROR when the limiter allows it, otherwise at DEBUG.
func (l *Limiter) Errorf(template string, args ...interface{}) {
	l.write((*zap.SugaredLogger).Errorf, template, args...)
}

func (l *Limiter) write(full func(*zap.SugaredLogger, string, ...interface{}), template string, args ...interface{}) {
	// current() already skips one frame; one more makes the caller the line that called Warnf / Errorf.
	s := current().Desugar().WithOptions(zap.AddCallerSkip(1)).Sugar()
	ok, held := l.allow()
	if !ok {
		s.Debugf(template, args...)
		return
	}
	if held > 0 {
		full(s, "%s (%d similar lines since the previous one were written at DEBUG)", fmt.Sprintf(template, args...), held)
		return
	}
	full(s, template, args...)
}
