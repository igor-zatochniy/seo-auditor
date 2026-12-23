package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

type requestBudgetKey struct{}
type politenessInterruptKey struct{}

var errPolitenessInterrupted = errors.New("host pause was interrupted by the audit lifecycle")

// requestBudget обмежує активний час URL-запиту. Очікування власних обмежень
// ввічливості (слот host, інтервал, Retry-After) не витрачає цей час: інакше
// одна пауза сервера перетворює решту черги на хибні помилки мережі.
type requestBudget struct {
	context.Context
	done       chan struct{}
	stopParent func() bool

	mu        sync.Mutex
	err       error
	timer     *time.Timer
	deadline  time.Time
	remaining time.Duration
	pauses    int
}

func withRequestBudget(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	budget := &requestBudget{Context: parent, done: make(chan struct{}), remaining: timeout}
	budget.mu.Lock()
	budget.startLocked()
	budget.mu.Unlock()
	budget.stopParent = context.AfterFunc(parent, func() { budget.finish(parent.Err()) })
	return budget, func() {
		budget.stopParent()
		budget.finish(context.Canceled)
	}
}

func requestBudgetFrom(ctx context.Context) *requestBudget {
	budget, _ := ctx.Value(requestBudgetKey{}).(*requestBudget)
	return budget
}

func (b *requestBudget) Value(key any) any {
	if _, ok := key.(requestBudgetKey); ok {
		return b
	}
	return b.Context.Value(key)
}

func (b *requestBudget) Done() <-chan struct{} { return b.done }

func (b *requestBudget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *requestBudget) Deadline() (time.Time, bool) {
	b.mu.Lock()
	deadline := b.deadline
	if b.pauses > 0 {
		deadline = time.Now().Add(b.remaining)
	}
	b.mu.Unlock()
	if parent, ok := b.Context.Deadline(); ok && parent.Before(deadline) {
		return parent, true
	}
	return deadline, true
}

func (b *requestBudget) startLocked() {
	b.deadline = time.Now().Add(b.remaining)
	b.timer = time.AfterFunc(b.remaining, b.expire)
}

func (b *requestBudget) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Таймер міг спрацювати одночасно з паузою.
	if b.pauses > 0 || time.Now().Before(b.deadline) {
		return
	}
	b.finishLocked(context.DeadlineExceeded)
}

func (b *requestBudget) finish(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.finishLocked(err)
}

func (b *requestBudget) finishLocked(err error) {
	if b.err != nil {
		return
	}
	b.err = err
	b.timer.Stop()
	close(b.done)
}

// pause зупиняє відлік до виклику поверненої функції.
func (b *requestBudget) pause() func() {
	b.mu.Lock()
	b.pauses++
	if b.pauses == 1 && b.err == nil {
		b.timer.Stop()
		b.remaining = max(time.Until(b.deadline), 0)
	}
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.pauses--
			if b.pauses == 0 && b.err == nil {
				b.startLocked()
			}
		})
	}
}

// Довга пауза сервера не має затримувати скасування аудиту.
func withPolitenessInterrupt(ctx, lifecycle context.Context) context.Context {
	return context.WithValue(ctx, politenessInterruptKey{}, lifecycle)
}

func politenessInterrupt(ctx context.Context) <-chan struct{} {
	if lifecycle, ok := ctx.Value(politenessInterruptKey{}).(context.Context); ok {
		return lifecycle.Done()
	}
	return nil
}
