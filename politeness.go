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
	"sync/atomic"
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
	// Пауз має вистачити на типове вікно ліміту в 5 хвилин.
	maxHostThrottleStrikes  = 45
	maxHostThrottleDuration = 10 * time.Minute
	maxHostSlowInterval     = 10 * time.Second
	// Коротка стеля паузи: довша проспала б початок нового вікна ліміту.
	maxHostPauseFactor    = 15
	hostRecoverySuccesses = 5
	// Одна сторінка з типовими HTTP_MAX_RETRIES=2 дає до трьох відповідей.
	maxPageUnavailableStrikes = 3
	hostStartConcurrency      = 4
	// Менше відповідей між двома відмовами не дають надійної оцінки ліміту.
	minHostEstimateSamples = 5
	// Стільки сторінок рівним темпом означають, що ліміт сайту зовсім поруч.
	hostSteadySuccesses = 20
	hostClimbSuccesses  = 8
	// На межі ліміту темп пробуємо підняти рідко: кожна відмова коштує паузи.
	hostHoldSuccesses  = 150
	hostProbeSuccesses = 30
	maxHostHoldFactor  = 4
	hostTrendSeconds   = 40.0
	maxQuickRefusals   = 3
	maxHostProbeStep   = 50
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
	// Нульовий interval означає, що ліміт host ще не визначено.
	onPace func(host string, interval time.Duration, slowed bool)
	// known — темп, який host дозволяв у попередніх аудитах.
	known map[string]time.Duration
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

	interval  time.Duration
	strikes   int
	struckAt  time.Time
	slowed    bool
	successes int
	// limited — сайт справді обмежує темп, а не віддав 503 на одній сторінці.
	limited bool

	// Для оцінки ліміту: коли почалися відмови, коли обхід почався або
	// відновився й скільки сторінок сайт віддав відтоді.
	throttledSince time.Time
	resumedAt      time.Time
	served         int
	paced          int
	lastStart      time.Time
	pace           time.Duration
	// refusedPace — темп, на якому сайт почав відмовляти після рівного обходу.
	refusedPace time.Duration
	// trend — середній проміжок між запитами приблизно за останню хвилину:
	// сайти рахують запити за вікно, тож відмова запізнюється щодо темпу.
	trend      time.Duration
	quick      int
	holdFactor int
	probeStep  int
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
	// parallel — зайняті слоти host у момент старту, разом із цим запитом.
	parallel int
	// page повертає місце в пам'яті, спільне для сторінок усіх аудитів.
	page func()
	once sync.Once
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

	// Зупинка аудиту не чекає черги до повільного сайту: запит ще не надіслано,
	// тож сторінку можна залишити для відновлення.
	explain := func(err error) error { return err }
	if lifecycle := politenessLifecycle(ctx); lifecycle != nil {
		interruptible, cancel := context.WithCancel(waitCtx)
		defer cancel()
		defer context.AfterFunc(lifecycle, cancel)()
		parent := waitCtx
		waitCtx = interruptible
		explain = func(err error) error {
			if lifecycle.Err() != nil && parent.Err() == nil && !errors.Is(err, errHostThrottled) {
				return errPolitenessInterrupted
			}
			return err
		}
	}

	state := m.retainState(key)
	// Файли відкритої сторінки не стоять у черзі за перевіркою картинок: скільки їх
	// завантажувати одночасно, вирішує сам браузер.
	queued, wait := time.Now(), pageFileWaitFrom(ctx)
	urgent := wait != nil && m.unrestricted(state)
	if err := m.waitForSlot(waitCtx, state, urgent); err != nil {
		m.releaseState(state)
		return nil, explain(err)
	}
	lease := &hostLease{manager: m, state: state}

	if err := m.waitForHostPause(waitCtx, state); err != nil {
		lease.release()
		return nil, explain(err)
	}
	if !urgent || !m.unrestricted(state) {
		if err := state.limiter.Wait(waitCtx); err != nil {
			lease.release()
			return nil, explain(err)
		}
	}
	page, err := takeSharedPage(waitCtx)
	if err != nil {
		lease.release()
		return nil, explain(err)
	}

	lease.page, lease.started = page, time.Now()
	if wait != nil {
		wait.total.Add(int64(lease.started.Sub(queued)))
	}
	m.mu.Lock()
	lease.parallel = state.inUse
	if gap := lease.started.Sub(state.lastStart); !state.lastStart.IsZero() && gap < maxHostSlowInterval {
		state.pace += (gap - state.pace) / 5
		if state.strikes == 0 && state.lastStart.After(state.resumedAt) {
			// Простій через обрив зв'язку не є темпом, який дозволив сайт.
			gap = min(gap, 4*state.interval)
			state.trend += time.Duration(float64(gap-state.trend) * min(gap.Seconds()/hostTrendSeconds, 1))
		}
	}
	if state.resumedAt.IsZero() {
		state.resumedAt = lease.started
	}
	state.lastStart = lease.started
	m.mu.Unlock()
	return lease, nil
}

type pageFileKey struct{}

// pageFileWait збирає, скільки файли сторінки чекали через наші обмеження темпу.
type pageFileWait struct{ total atomic.Int64 }

// withPageFiles позначає запити сторінки, відкритої в браузері. Штучна пауза між
// ними показала б швидкий сайт повільним.
func withPageFiles(ctx context.Context) (context.Context, *pageFileWait) {
	wait := &pageFileWait{}
	return context.WithValue(ctx, pageFileKey{}, wait), wait
}

func pageFileWaitFrom(ctx context.Context) *pageFileWait {
	wait, _ := ctx.Value(pageFileKey{}).(*pageFileWait)
	return wait
}

// unrestricted — сайт ще не просив сповільнитися, і режим обходу дозволяє поспішати.
func (m *hostPolicyManager) unrestricted(state *hostPolicyState) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.adaptive && !state.limited && state.strikes == 0 && state.interval <= m.interval
}

func (m *hostPolicyManager) waitForSlot(ctx context.Context, state *hostPolicyState, urgent bool) error {
	for {
		m.mu.Lock()
		if urgent || state.inUse < state.limit {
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
		limiter:  rate.NewLimiter(rate.Every(m.interval), 1),
		limit:    m.startConcurrency(),
		ceiling:  m.maxConcurrent,
		changed:  make(chan struct{}),
		interval: m.interval,
		lastUsed: time.Now(),
	}
	m.states[key] = state
	if known := min(m.known[key], maxHostSlowInterval); known > m.interval {
		// Перший крок угору робимо рано: ліміт могли змінити або зняти.
		state.limited, state.limit = true, min(state.limit, 2)
		state.refusedPace, state.successes = known*100/103, hostHoldSuccesses-hostProbeSuccesses
		m.setIntervalLocked(key, state, known)
	}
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

func (m *hostPolicyManager) waitForHostPause(ctx context.Context, state *hostPolicyState) error {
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
// поступово повертають темп. started — коли запит пішов до сервера.
func (m *hostPolicyManager) observeResponse(target *url.URL, statusCode int, retryAfter string, started time.Time) {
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
	// Запити, що пішли до відмови, належать тій самій події: 16 одночасних
	// відмов — це одна відмова, а запізнілий успіх ще не означає відновлення.
	sameEvent := state.strikes > 0 && started.Before(state.struckAt)
	deadline, announced := retryAfterDeadline(retryAfter, now, m.maxRetryAfter)
	if !isThrottlingStatus(statusCode) {
		if sameEvent {
			state.served++
			return
		}
		m.recoverLocked(key, state, now)
		return
	}
	if sameEvent {
		if announced && state.slowed && deadline.After(state.retryUntil) {
			state.retryUntil = deadline
		}
		return
	}
	state.round = 0
	state.strikes++
	state.struckAt = now
	state.successes = 0
	if !announced && statusCode == http.StatusServiceUnavailable && state.strikes <= maxPageUnavailableStrikes {
		// Кілька 503 без Retry-After можуть стосуватися однієї зламаної сторінки:
		// лише сповільнюємось і швидко повертаємо звичайний темп.
		m.setIntervalLocked(key, state, m.slowerInterval(state.interval*3/2))
		return
	}
	strike := state.strikes
	if announced {
		// Retry-After: 0 у кожній відповіді не повинен створювати щільний цикл.
		strike--
	} else if statusCode == http.StatusServiceUnavailable {
		strike -= maxPageUnavailableStrikes
	}
	if strike > 0 {
		if own := now.Add(m.throttlePause(state, strike)); own.After(deadline) {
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
		state.slowed, state.limited = true, true
		next := m.refusedInterval(state)
		state.throttledSince, state.probeStep = now, 0
		m.setIntervalLocked(key, state, next)
	}
}

// refusedInterval обирає темп після відмови. Відмова після рівного обходу
// означає, що ліміт трохи нижчий за середній темп останньої хвилини.
func (m *hostPolicyManager) refusedInterval(state *hostPolicyState) time.Duration {
	switch {
	case state.interval > m.interval && state.paced >= hostSteadySuccesses:
		pace := max(state.interval, state.trend)
		if change := state.refusedPace - pace; change.Abs() <= pace/10 {
			state.holdFactor = min(max(state.holdFactor, 1)*2, maxHostHoldFactor)
		} else {
			state.holdFactor = 1
		}
		state.refusedPace, state.quick = pace, 0
	case state.refusedPace > 0 && state.quick < maxQuickRefusals:
		// Сайт ще рахує запити попереднього вікна: ліміт майже той самий.
		state.quick++
		state.refusedPace = state.refusedPace * 104 / 100
	default:
		state.refusedPace, state.quick, state.holdFactor = 0, 0, 1
		return m.slowerInterval(max(state.interval*3/2, state.pace*3/2))
	}
	return m.slowerInterval(max(state.refusedPace*108/100, state.interval))
}

// resumedInterval уточнює темп, коли пауза закінчилася. Після різкого старту
// сайт віддає пачку сторінок і мовчить: його ліміт — це пачка разом із паузою.
func (m *hostPolicyManager) resumedInterval(state *hostPolicyState, now time.Time) time.Duration {
	if state.refusedPace > 0 || state.resumedAt.IsZero() || state.served < minHostEstimateSamples {
		return state.interval
	}
	average := now.Sub(state.resumedAt) / time.Duration(state.served) * 21 / 20
	return m.slowerInterval(max(average, state.interval))
}

func (m *hostPolicyManager) slowerInterval(interval time.Duration) time.Duration {
	return min(interval, max(maxHostSlowInterval, m.interval))
}

// throttlePause дає лічильнику сайту звільнити місце для кількох запитів:
// миттєва повторна спроба лише додала б ще одну відмову.
func (m *hostPolicyManager) throttlePause(state *hostPolicyState, strike int) time.Duration {
	longest := maxHostPauseFactor * m.pauseBase
	delay := min(max(m.pauseBase, 3*state.interval), longest)
	for i := 1; i < strike && delay < longest; i++ {
		delay *= 2
	}
	return min(delay, longest)
}

func (m *hostPolicyManager) recoverLocked(key string, state *hostPolicyState, now time.Time) {
	resumed := state.slowed
	state.strikes = 0
	state.slowed = false
	if resumed {
		next := m.resumedInterval(state, now)
		state.resumedAt, state.served, state.paced, state.trend = now, 0, 0, next
		m.setIntervalLocked(key, state, next)
	}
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
	state.paced++
	state.successes++
	// Частоту вже обмежує інтервал, тож паралельність має лише покрити час
	// відповіді: інакше повільний сайт обходився б значно довше.
	if need := m.pacedConcurrency(state); state.limit < need {
		state.limit = need
		state.notifyLocked()
	}
	next := m.recoveredInterval(state)
	if next == state.interval {
		return
	}
	state.successes = 0
	if next <= m.interval {
		state.limited, state.refusedPace, state.probeStep = false, 0, 0
	}
	m.setIntervalLocked(key, state, next)
}

// allowStaticPace пришвидшує лише перевірку файлів: заголовок картинки сервер
// віддає без PHP і бази. Перша ж відмова поверне звичайні правила темпу, а
// кількість одночасних запитів лишається тією самою.
func (m *hostPolicyManager) allowStaticPace(target *url.URL, interval time.Duration) {
	key, err := hostPolicyKey(target)
	if err != nil || !m.adaptive || interval >= m.interval {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.getOrCreateStateLocked(key)
	if !state.limited && state.strikes == 0 && state.interval <= m.interval {
		state.limiter.SetLimit(rate.Every(interval))
	}
}

// forgetOutage скасовує обмеження, які з'явилися через обрив зв'язку.
func (m *hostPolicyManager) forgetOutage(target *url.URL) {
	key, err := hostPolicyKey(target)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.getOrCreateStateLocked(key)
	state.ceiling, state.calm, state.failStreak, state.lastStart = m.maxConcurrent, 0, 0, time.Time{}
	if start := min(m.startConcurrency(), state.ceiling); !state.limited && state.limit < start {
		state.limit = start
		state.notifyLocked()
	}
}

func (m *hostPolicyManager) pacedConcurrency(state *hostPolicyState) int {
	if state.held > 0 {
		return min(int(state.held/state.interval)+2, state.ceiling)
	}
	if state.paced < hostRecoverySuccesses {
		return state.limit
	}
	return state.ceiling
}

// recoveredInterval підіймає темп після серії успішних сторінок. Поки ліміт
// невідомий, кроки часті; біля темпу останньої відмови — рідкі, але кожен
// наступний успішний крок удвічі більший, щоб помітити знятий ліміт.
func (m *hostPolicyManager) recoveredInterval(state *hostPolicyState) time.Duration {
	edge := state.refusedPace * 103 / 100
	var next time.Duration
	switch {
	case !state.limited:
		if state.successes < hostRecoverySuccesses {
			return state.interval
		}
		next = m.interval
	case state.refusedPace == 0 || state.interval > edge:
		if state.successes < hostClimbSuccesses {
			return state.interval
		}
		next = max(state.interval*9/10, edge)
	default:
		wait := hostHoldSuccesses * max(state.holdFactor, 1)
		if state.probeStep > 0 {
			wait = hostProbeSuccesses
		}
		if state.successes < wait {
			return state.interval
		}
		state.probeStep = min(max(state.probeStep*2, 3), maxHostProbeStep)
		next = state.interval * time.Duration(100-state.probeStep) / 100
	}
	return max(next, m.interval)
}

func (m *hostPolicyManager) setIntervalLocked(key string, state *hostPolicyState, interval time.Duration) {
	if interval == state.interval {
		m.reportPaceLocked(key, state)
		return
	}
	slog.Info("Темп запитів до host змінено", "host", key, "interval", interval.String(), "previous", state.interval.String(), "strikes", state.strikes)
	state.interval = interval
	state.limiter.SetLimit(rate.Every(interval))
	m.reportPaceLocked(key, state)
}

// paceKnown відрізняє оцінений ліміт від різкого старту, який ще не показує,
// скільки сторінок сайт віддає насправді.
func (s *hostPolicyState) paceKnown() bool {
	return s.refusedPace > 0 || !s.throttledSince.After(s.resumedAt)
}

func (m *hostPolicyManager) reportPaceLocked(key string, state *hostPolicyState) {
	if m.onPace == nil {
		return
	}
	limited := state.limited && state.interval > m.interval
	interval := state.interval
	if limited && !state.paceKnown() {
		interval = 0
	}
	m.onPace(key, interval, limited)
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
		if l.page != nil {
			l.page()
		}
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

	t.policies.observeResponse(req.URL, resp.StatusCode, resp.Header.Get("Retry-After"), lease.started)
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

// finishedBody повідомляє, що сторінку дочитано до кінця.
type finishedBody struct {
	io.ReadCloser
	finished func()
	once     sync.Once
}

func (b *finishedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(b.finished)
	}
	return n, err
}
