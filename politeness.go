package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor/internal/crawler"
	"golang.org/x/time/rate"
)

const (
	DefaultMaxConcurrentPerHost  = 2
	MaxPerHostConcurrency        = 16
	DefaultHostStateCacheSize    = 4096
	DefaultRobotsCacheTTL        = time.Hour
	MaxRobotsCacheTTL            = 24 * time.Hour
	DefaultRobotsCacheMaxEntries = 64
	DefaultRobotsCacheMaxWeight  = int64(16 * 1024 * 1024)
	DefaultRobotsLoadConcurrency = 2
	MaxRetryAfterDelay           = 5 * time.Minute
)

const (
	// Сервер, що безперервно відповідає 429/503, не можна чекати нескінченно.
	maxHostThrottleStrikes  = 8
	maxHostThrottleDuration = 10 * time.Minute
	maxHostSlowInterval     = 10 * time.Second
	maxHostPause            = time.Minute
	hostRecoverySuccesses   = 5
	// Одна сторінка з типовими HTTP_MAX_RETRIES=2 дає до трьох відповідей.
	maxPageUnavailableStrikes = 3
	hostProbeSuccesses        = 30
)

// Змінна дозволяє тестам не чекати реальних пауз.
var hostPauseBase = time.Second

var errHostThrottled = errors.New("host keeps limiting requests with HTTP 429/503")

type hostPolicyManager struct {
	mu            sync.Mutex
	states        map[string]*hostPolicyState
	interval      time.Duration
	maxConcurrent int
	maxEntries    int
	maxRetryAfter time.Duration
	pauseBase     time.Duration
}

// Адаптивні поля змінюються лише під hostPolicyManager.mu.
type hostPolicyState struct {
	limiter    *rate.Limiter
	inUse      int
	limit      int
	changed    chan struct{}
	active     int
	lastUsed   time.Time
	retryUntil time.Time

	interval       time.Duration
	steadyInterval time.Duration
	strikes        int
	successes      int
	throttledSince time.Time
}

type hostLease struct {
	manager *hostPolicyManager
	state   *hostPolicyState
	once    sync.Once
}

func newHostPolicyManager(
	interval time.Duration,
	maxConcurrent int,
	maxEntries int,
	maxRetryAfter time.Duration,
) *hostPolicyManager {
	return &hostPolicyManager{
		states:        make(map[string]*hostPolicyState),
		interval:      interval,
		maxConcurrent: max(maxConcurrent, 1),
		maxEntries:    maxEntries,
		maxRetryAfter: maxRetryAfter,
		pauseBase:     hostPauseBase,
	}
}

func (m *hostPolicyManager) acquire(ctx context.Context, target *url.URL) (*hostLease, error) {
	key, err := hostPolicyKey(target)
	if err != nil {
		return nil, err
	}

	// Черга до host не є повільністю сторінки: бюджет URL на цей час зупинено,
	// а очікування обмежує батьківський context операції.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	waitCtx := ctx
	for budget := requestBudgetFrom(ctx); budget != nil; budget = requestBudgetFrom(waitCtx) {
		defer budget.pause()()
		waitCtx = budget.Context
	}

	state := m.retainState(key)
	if err := m.waitForSlot(waitCtx, state); err != nil {
		m.releaseState(state)
		return nil, err
	}
	lease := &hostLease{manager: m, state: state}

	if err := m.waitForHostPause(waitCtx, politenessInterrupt(ctx), state); err != nil {
		lease.release()
		return nil, err
	}
	if err := state.limiter.Wait(waitCtx); err != nil {
		lease.release()
		return nil, err
	}

	return lease, nil
}

func (m *hostPolicyManager) waitForSlot(ctx context.Context, state *hostPolicyState) error {
	for {
		m.mu.Lock()
		if state.inUse < state.limit {
			state.inUse++
			m.mu.Unlock()
			return nil
		}
		changed := state.changed
		m.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (s *hostPolicyState) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (m *hostPolicyManager) retainState(key string) *hostPolicyState {
	m.mu.Lock()
	defer m.mu.Unlock()

	state := m.getOrCreateStateLocked(key)
	state.active++
	state.lastUsed = time.Now()
	return state
}

func (m *hostPolicyManager) getOrCreateStateLocked(key string) *hostPolicyState {
	if state, ok := m.states[key]; ok {
		return state
	}

	if len(m.states) >= m.maxEntries {
		var oldestKey string
		var oldestTime time.Time
		for candidateKey, candidate := range m.states {
			if candidate.active != 0 {
				continue
			}
			if oldestKey == "" || candidate.lastUsed.Before(oldestTime) {
				oldestKey = candidateKey
				oldestTime = candidate.lastUsed
			}
		}
		if oldestKey != "" {
			delete(m.states, oldestKey)
		}
	}

	state := &hostPolicyState{
		limiter:        rate.NewLimiter(rate.Every(m.interval), 1),
		limit:          m.maxConcurrent,
		changed:        make(chan struct{}),
		interval:       m.interval,
		steadyInterval: m.interval,
		lastUsed:       time.Now(),
	}
	m.states[key] = state
	return state
}

func (m *hostPolicyManager) releaseState(state *hostPolicyState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state.active > 0 {
		state.active--
	}
	state.lastUsed = time.Now()
}

func (m *hostPolicyManager) waitForHostPause(ctx context.Context, interrupted <-chan struct{}, state *hostPolicyState) error {
	for {
		m.mu.Lock()
		delay := time.Until(state.retryUntil)
		exhausted := state.strikes >= maxHostThrottleStrikes ||
			state.strikes > 0 && time.Since(state.throttledSince) >= maxHostThrottleDuration
		m.mu.Unlock()

		if delay <= 0 {
			return nil
		}
		// Після закінчення паузи один запит знову перевірить сервер.
		if exhausted {
			return errHostThrottled
		}

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-interrupted:
			timer.Stop()
			return errPolitenessInterrupted
		case <-timer.C:
		}
	}
}

func isThrottlingStatus(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || statusCode == http.StatusServiceUnavailable
}

// observeResponse пристосовує темп до сервера: 429/503 зупиняють чергу host,
// подовжують інтервал і залишають один одночасний запит. Успішні відповіді
// поступово повертають налаштований темп.
func (m *hostPolicyManager) observeResponse(target *url.URL, statusCode int, retryAfter string) {
	key, err := hostPolicyKey(target)
	if err != nil {
		return
	}
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.getOrCreateStateLocked(key)
	state.lastUsed = now
	if !isThrottlingStatus(statusCode) {
		m.recoverLocked(key, state)
		return
	}

	if state.strikes == 0 {
		state.throttledSince = now
		state.steadyInterval = state.interval
	}
	state.strikes++
	state.successes = 0
	deadline, announced := retryAfterDeadline(retryAfter, now, m.maxRetryAfter)
	if !announced && statusCode == http.StatusServiceUnavailable && state.strikes <= maxPageUnavailableStrikes {
		// Кілька 503 без Retry-After можуть стосуватися однієї зламаної сторінки:
		// лише сповільнюємось і швидко повертаємо звичайний темп.
		state.steadyInterval = 0
		m.setIntervalLocked(key, state, m.slowerInterval(state.interval*3/2))
		return
	}
	if state.steadyInterval == 0 {
		state.steadyInterval = m.interval
	}
	strike := state.strikes
	if announced {
		// Retry-After: 0 у кожній відповіді не повинен створювати щільний цикл.
		strike--
	} else if statusCode == http.StatusServiceUnavailable {
		strike -= maxPageUnavailableStrikes
	}
	if strike > 0 {
		if own := now.Add(m.throttlePause(strike)); own.After(deadline) {
			deadline = own
		}
	}
	if deadline.After(state.retryUntil) {
		state.retryUntil = deadline
	}
	state.limit = 1
	m.setIntervalLocked(key, state, m.slowerInterval(state.interval*2))
}

func (m *hostPolicyManager) slowerInterval(interval time.Duration) time.Duration {
	return min(interval, max(maxHostSlowInterval, m.interval))
}

func (m *hostPolicyManager) throttlePause(strike int) time.Duration {
	delay := m.pauseBase
	for i := 1; i < strike && delay < maxHostPause; i++ {
		delay *= 2
	}
	return min(delay, maxHostPause)
}

func (m *hostPolicyManager) recoverLocked(key string, state *hostPolicyState) {
	state.strikes = 0
	if state.interval <= m.interval {
		if state.limit != m.maxConcurrent {
			state.limit = m.maxConcurrent
			state.notifyLocked()
		}
		return
	}
	state.successes++
	// Темп, на якому сервер уже відмовляв, повторно пробуємо обережно.
	cautious := max(m.interval, state.steadyInterval*3/2)
	switch {
	case state.interval > cautious && state.successes >= hostRecoverySuccesses:
		m.setIntervalLocked(key, state, max(cautious, state.interval/2))
	case state.interval <= cautious && state.successes >= hostProbeSuccesses:
		m.setIntervalLocked(key, state, max(m.interval, state.interval*9/10))
	default:
		return
	}
	state.successes = 0
}

func (m *hostPolicyManager) setIntervalLocked(key string, state *hostPolicyState, interval time.Duration) {
	if interval == state.interval {
		return
	}
	slog.Info("Темп запитів до host змінено", "host", key, "interval", interval.String(), "previous", state.interval.String(), "strikes", state.strikes)
	state.interval = interval
	state.limiter.SetLimit(rate.Every(interval))
}

func hostPolicyKey(target *url.URL) (string, error) {
	if target == nil {
		return "", fmt.Errorf("cannot apply host policy to URL without host")
	}
	host, err := crawler.NormalizeHostname(target.Hostname())
	if err != nil {
		return "", fmt.Errorf("cannot apply host policy: %w", err)
	}
	return host, nil
}

func retryAfterDeadline(value string, now time.Time, maximum time.Duration) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}

	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		maximumSeconds := int64(maximum / time.Second)
		if seconds > maximumSeconds {
			return now.Add(maximum), true
		}
		delay := time.Duration(seconds) * time.Second
		return now.Add(delay), true
	}

	parsed, err := http.ParseTime(value)
	if err != nil {
		return time.Time{}, false
	}
	delay := parsed.Sub(now)
	if delay <= 0 {
		return now, true
	}
	if delay > maximum {
		delay = maximum
	}
	return now.Add(delay), true
}

func (l *hostLease) release() {
	l.once.Do(func() {
		l.manager.mu.Lock()
		l.state.inUse--
		l.state.notifyLocked()
		l.manager.mu.Unlock()
		l.manager.releaseState(l.state)
	})
}

type politeRoundTripper struct {
	base     http.RoundTripper
	policies *hostPolicyManager
}

func (t *politeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	lease, err := t.policies.acquire(req.Context(), req.URL)
	if err != nil {
		return nil, fmt.Errorf("acquire host request slot: %w", err)
	}

	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil {
		lease.release()
		return nil, err
	}

	t.policies.observeResponse(req.URL, resp.StatusCode, resp.Header.Get("Retry-After"))
	if resp.Body == nil {
		lease.release()
		return resp, nil
	}
	resp.Body = &releaseOnCloseBody{ReadCloser: resp.Body, release: lease.release}
	return resp, nil
}

type releaseOnCloseBody struct {
	io.ReadCloser
	release func()
	once    sync.Once
}

func (b *releaseOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}
