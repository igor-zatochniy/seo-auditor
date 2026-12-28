package main

import (
	"context"
	"net/url"
	"strings"
	"sync"
)

// Скільки сторінок одночасно розбирають усі аудити разом, навіть якщо пам'яті багато.
const maxSharedPages = 64

// auditCapacity ділить між одночасними аудитами те, що в програми одне на всіх:
// пам'ять для розбору сторінок, браузер і теку зі звітами.
type auditCapacity struct {
	pages     chan struct{}
	browser   chan struct{}
	reporting sync.Mutex
}

func newAuditCapacity(cfg Config) *auditCapacity {
	pages := max(sharedPages(availableMemory(), cfg), withCrawlSpeed(cfg).Workers, 1)
	return &auditCapacity{pages: make(chan struct{}, pages), browser: make(chan struct{}, 1)}
}

// sharedPages не дає кільком аудитам разом зайняти більше пам'яті, ніж є.
func sharedPages(memoryLimit int64, cfg Config) int {
	return int(min(pagesInMemory(memoryLimit, cfg), maxSharedPages))
}

type auditCapacityKey struct{}
type sharedPageKey struct{}

func withAuditCapacity(ctx context.Context, capacity *auditCapacity) context.Context {
	return context.WithValue(ctx, auditCapacityKey{}, capacity)
}

func auditCapacityFrom(ctx context.Context) *auditCapacity {
	capacity, _ := ctx.Value(auditCapacityKey{}).(*auditCapacity)
	return capacity
}

// withSharedPage позначає запит сторінки, яку доведеться розбирати. Перевірка картинок
// і чужих посилань пам'яті майже не потребує, тому місця серед сторінок не займає.
func withSharedPage(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedPageKey{}, true)
}

// takeSharedPage чекає на вільне місце серед сторінок усіх аудитів.
func takeSharedPage(ctx context.Context) (release func(), err error) {
	capacity := auditCapacityFrom(ctx)
	if shared, _ := ctx.Value(sharedPageKey{}).(bool); !shared || capacity == nil {
		return func() {}, nil
	}
	return takePlace(ctx, capacity.pages)
}

// takeBrowser пускає аудити у браузер по черзі: дві сторінки, відкриті разом, заважали б
// одна одній, і LCP показав би швидкий сайт повільним. Зупинка аудиту черги не чекає.
func takeBrowser(ctx context.Context) (release func(), err error) {
	capacity := auditCapacityFrom(ctx)
	if capacity == nil {
		return func() {}, nil
	}
	lifecycle := politenessLifecycle(ctx)
	if lifecycle == nil {
		return takePlace(ctx, capacity.browser)
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(lifecycle, cancel)()
	if release, err = takePlace(waitCtx, capacity.browser); err != nil && ctx.Err() == nil {
		err = errPolitenessInterrupted
	}
	return release, err
}

func takePlace(ctx context.Context, places chan struct{}) (func(), error) {
	select {
	case places <- struct{}{}:
		return sync.OnceFunc(func() { <-places }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// auditHosts називає сайти аудиту. Адреси з www і без нього — той самий сайт.
func auditHosts(addresses ...string) map[string]bool {
	hosts := make(map[string]bool)
	for _, address := range addresses {
		u, err := url.Parse(address)
		if err != nil {
			continue
		}
		if host, err := hostPolicyKey(u); err == nil {
			hosts[strings.TrimPrefix(host, "www.")] = true
		}
	}
	return hosts
}
