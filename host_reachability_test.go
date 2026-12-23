package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestOutageIsWaitedOutInsteadOfFailingPages(t *testing.T) {
	target, _ := url.Parse("https://shop.example/page")
	dropped := &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
	newFixture := func(offlineFor time.Duration) (*hostReachability, *atomic.Int64, *[]bool) {
		started := time.Now()
		probes, reports := &atomic.Int64{}, &[]bool{}
		r := newHostReachability(withHostOutageObserver(context.Background(), func(_ string, active bool) { *reports = append(*reports, active) }),
			roundTripFunc(func(req *http.Request) (*http.Response, error) {
				probes.Add(1)
				if time.Since(started) < offlineFor {
					return nil, dropped
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
			}))
		return r, probes, reports
	}
	restart := func(r *hostReachability, since time.Time, err error) (bool, error) {
		return r.restartPage(t.Context(), target.String(), since, err)
	}

	t.Run("host that never answered", func(t *testing.T) {
		r, probes, _ := newFixture(time.Hour)
		if again, err := restart(r, time.Now(), dropped); again || err != nil || probes.Load() != 0 {
			t.Fatalf("restart=%v error=%v probes=%d", again, err, probes.Load())
		}
	})
	t.Run("short outage", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _, reports := newFixture(5 * time.Minute)
			r.markResponded(target)
			since := time.Now()
			results := make(chan bool, 16)
			for range 16 {
				go func() {
					again, err := r.restartPage(context.Background(), target.String(), since, dropped)
					results <- again && err == nil
				}()
			}
			for range 16 {
				if !<-results {
					t.Fatal("a page was not restarted after the outage")
				}
			}
			if waited := time.Since(since); waited < 5*time.Minute || waited > 6*time.Minute {
				t.Fatalf("waited %s", waited)
			}
			if fmt.Sprint(*reports) != "[true false]" {
				t.Fatalf("reports=%v", *reports)
			}
		})
	})
	t.Run("long outage", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _, _ := newFixture(24 * time.Hour)
			r.markResponded(target)
			since := time.Now()
			if again, err := r.restartPage(context.Background(), target.String(), since, dropped); again || !errors.Is(err, errHostUnreachable) {
				t.Fatalf("restart=%v error=%v", again, err)
			}
			if waited := time.Since(since); waited < maxHostOutage || waited > maxHostOutage+time.Minute {
				t.Fatalf("waited %s", waited)
			}
		})
	})
	t.Run("one page", func(t *testing.T) {
		r, _, reports := newFixture(0)
		r.markResponded(target)
		// Обірвану сторінку перевіряємо ще раз, а повільну чи помилкову — ні.
		for err, want := range map[error]bool{
			io.ErrUnexpectedEOF:             true,
			context.DeadlineExceeded:        false,
			errors.New("HTML is too large"): false,
			errPolitenessInterrupted:        false,
		} {
			if again, stop := restart(r, time.Now(), err); again != want || stop != nil {
				t.Errorf("%v: restart=%v error=%v", err, again, stop)
			}
		}
		if len(*reports) != 0 {
			t.Fatalf("reports=%v", *reports)
		}
	})
	t.Run("stopped audit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _, reports := newFixture(time.Hour)
			r.markResponded(target)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if again, err := r.restartPage(ctx, target.String(), time.Now(), dropped); again || !errors.Is(err, errPolitenessInterrupted) {
				t.Fatalf("restart=%v error=%v", again, err)
			}
			if fmt.Sprint(*reports) != "[true false]" {
				t.Fatalf("reports=%v", *reports)
			}
		})
	})
}
