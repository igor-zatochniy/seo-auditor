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
	maxHostThrottleStrikes  = 16
	maxHostThrottleDuration = 10 * time.Minute
	maxHostSlowInterval     = 10 * time.Second
	// Коротка стеля паузи: довша проспала б початок нового вікна ліміту.
	maxHostPauseFactor    = 15
	hostRecoverySuccesses = 5
	// Одна сторінка з типовими HTTP_MAX_RETRIES=2 дає до трьох відповідей.
	maxPageUnavailableStrikes = 3
	hostProbeSuccesses        = 30
	hostStartConcurrency      = 4
	// Менше відповідей між двома відмовами не дають надійної оцінки ліміту.
	minHostEstimateSamples = 5
	// Вищу межу перевіряємо після стількох сторінок без збоїв на кожен дозволений запит.
	hostCeilingProbe = 25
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
	// adaptive розганяє паралельність від hostStartConcurrency до maxConcurrent,
	// доки host відповідає так само швидко, як на початку.
	adaptive bool
	// onPace отримує кожну зміну темпу під m.mu, тому не має блокуватися.
	onPace func(host string, interval time.Duration, slowed bool)
}

type hostPaceKey struct{}

// withHostPace дає web-інтерфейсу пояснити, чому обхід сповільнився.
func withHostPace(ctx context.Context, observe func(host string, interval time.Duration, slowed bool)) context.Context {
	return context.WithValue(ctx, hostPaceKey{}, observe)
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
	slowed         bool
	successes      int
	throttledSince time.Time

	// Для оцінки ліміту: коли почалася попередня відмова і скільки успіхів було потім.
	served    int
	lastStart time.Time
	pace      time.Duration
	// Для розгону: згладжений і найкращий час зайнятості слота.
	held     time.Duration
	bestHeld time.Duration
	round    int
	settled  bool
	// ceiling — найбільша паралельність, яку host витримав без збоїв.
	ceiling    int
	calm       int
	failStreak int
}

type hostLease struct {
	manager *hostPolicyManager
	state   *hostPolicyState
	started time.Time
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

	lease.started = time.Now()
	m.mu.Lock()
	if gap := lease.started.Sub(state.lastStart); !state.lastStart.IsZero() && gap < maxHostSlowInterval {
		state.pace += (gap - state.pace) / 5
	}
	state.lastStart = lease.started
	m.mu.Unlock()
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
		limit:          m.startConcurrency(),
		ceiling:        m.maxConcurrent,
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

func (m *hostPolicyManager) startConcurrency() int {
	if m.adaptive {
		return min(hostStartConcurrency, m.maxConcurrent)
	}
	return m.maxConcurrent
}

// observeHeldLocked розганяє обхід, доки сторінки віддаються без затримки, і
// зменшує паралельність, коли відповіді сповільнились: далі host лише стояв би в черзі.
func (m *hostPolicyManager) observeHeldLocked(state *hostPolicyState, held time.Duration) {
	if !m.adaptive || state.slowed || state.strikes > 0 {
		return
	}
	if state.held == 0 {
		state.held = held
	}
	state.held += (held - state.held) / 5
	state.round++
	if state.round < state.limit {
		return
	}
	state.round = 0
	if state.bestHeld == 0 || state.held < state.bestHeld {
		state.bestHeld = state.held
	}
	switch {
	case state.held > 3*state.bestHeld+300*time.Millisecond:
		state.settled = true
		state.limit = max(state.limit*3/4, min(2, m.maxConcurrent))
	case state.interval > m.interval || state.limit >= state.ceiling || state.held > 2*state.bestHeld+200*time.Millisecond:
		return
	case state.settled:
		state.limit++
	default:
		state.limit = min(state.limit+max(state.limit/2, 1), state.ceiling)
	}
	state.notifyLocked()
}

// observeFailure рахує поспіль таймаути й HTTP 5xx. Одна зламана сторінка темп
// не змінює, а суцільна серія означає, що host перевантажено.
func (m *hostPolicyManager) observeFailure(lease *hostLease) (concurrency int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := lease.state
	concurrency = state.inUse
	if !m.adaptive {
		return concurrency
	}
	state.failStreak++
	if state.failStreak >= max(state.limit, hostStartConcurrency) {
		state.failStreak = 0
		m.lowerCeilingLocked(state, state.limit/2)
	}
	return concurrency
}

// observeTransient викликається, коли сторінка після збою відкрилася з повтору:
// отже, host не витримав саме такої кількості одночасних запитів.
func (m *hostPolicyManager) observeTransient(lease *hostLease, concurrency int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.adaptive && concurrency > 1 {
		m.lowerCeilingLocked(lease.state, concurrency-1)
	}
}

func (m *hostPolicyManager) lowerCeilingLocked(state *hostPolicyState, ceiling int) {
	state.settled, state.round, state.calm = true, 0, 0
	state.ceiling = max(min(state.ceiling, ceiling), 1)
	state.limit = min(state.limit, state.ceiling)
}

func isOverloadStatus(statusCode int) bool {
	return statusCode == http.StatusInternalServerError || statusCode == http.StatusBadGateway || statusCode == http.StatusGatewayTimeout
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
	if isOverloadStatus(statusCode) && m.adaptive {
		return
	}
	if !isThrottlingStatus(statusCode) {
		m.recoverLocked(key, state)
		return
	}
	state.round = 0

	if state.strikes == 0 {
		state.steadyInterval = m.sustainableInterval(state, now)
		state.throttledSince, state.served = now, 0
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
		state.steadyInterval = m.interval * 3 / 2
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
	// Відмови поспіль означають одну подію: сервер ще не скинув лічильник.
	// Далі зростає лише пауза, інакше темп упав би у 8 разів замість двох.
	if !state.slowed {
		state.slowed = true
		m.setIntervalLocked(key, state, m.slowerInterval(max(state.interval*2, state.pace*2, state.steadyInterval)))
	}
}

// sustainableInterval оцінює дозволений темп. Між початками двох відмов host
// прийняв стільки запитів, скільки дозволяє його ліміт, тому час на один
// запит разом із вимушеною паузою і є потрібним інтервалом.
func (m *hostPolicyManager) sustainableInterval(state *hostPolicyState, now time.Time) time.Duration {
	if state.throttledSince.IsZero() || state.served < minHostEstimateSamples {
		return max(state.interval, state.pace) * 3 / 2
	}
	return max(m.interval, now.Sub(state.throttledSince)/time.Duration(state.served)*21/20)
}

func (m *hostPolicyManager) slowerInterval(interval time.Duration) time.Duration {
	return min(interval, max(maxHostSlowInterval, m.interval))
}

func (m *hostPolicyManager) throttlePause(strike int) time.Duration {
	delay, longest := m.pauseBase, maxHostPauseFactor*m.pauseBase
	for i := 1; i < strike && delay < longest; i++ {
		delay *= 2
	}
	return min(delay, longest)
}

func (m *hostPolicyManager) recoverLocked(key string, state *hostPolicyState) {
	state.strikes = 0
	state.slowed = false
	state.failStreak = 0
	state.served++
	if state.calm++; state.calm >= hostCeilingProbe*state.ceiling && state.ceiling < m.maxConcurrent {
		state.ceiling++
		state.calm = 0
	}
	if state.interval <= m.interval {
		if start := min(m.startConcurrency(), state.ceiling); state.limit < start {
			state.limit = start
			state.notifyLocked()
		}
		return
	}
	state.successes++
	// Темп, на якому сервер уже відмовляв, повторно пробуємо обережно.
	cautious := max(m.interval, state.steadyInterval)
	switch {
	case state.interval > cautious && state.successes >= hostRecoverySuccesses:
		m.setIntervalLocked(key, state, max(cautious, state.interval/2))
	case state.interval <= cautious && state.successes >= hostProbeSuccesses:
		m.setIntervalLocked(key, state, max(m.interval, state.interval*9/10))
	default:
		return
	}
	state.successes = 0
	// Частоту вже обмежує інтервал: без другого запиту повільний сайт
	// обходився б удвічі довше ще сотні сторінок після однієї відмови.
	if state.limit < state.ceiling {
		state.limit++
		state.notifyLocked()
	}
}

func (m *hostPolicyManager) setIntervalLocked(key string, state *hostPolicyState, interval time.Duration) {
	if interval == state.interval {
		return
	}
	slog.Info("Темп запитів до host змінено", "host", key, "interval", interval.String(), "previous", state.interval.String(), "strikes", state.strikes)
	state.interval = interval
	state.limiter.SetLimit(rate.Every(interval))
	if m.onPace != nil {
		m.onPace(key, interval, interval > m.interval)
	}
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
		if !l.started.IsZero() {
			l.manager.observeHeldLocked(l.state, time.Since(l.started))
		}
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
