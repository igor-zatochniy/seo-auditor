package main

import (
	"bytes"
	"io"
	"net/http"
	"sync"
)

// pagePrefetch віддає обходу відповіді, отримані під час перевірки стартової
// адреси, щоб той самий URL не завантажувався двічі. Кожна відповідь одноразова.
type pagePrefetch struct {
	base  http.RoundTripper
	mu    sync.Mutex
	pages map[string]prefetchedPage
}

type prefetchedPage struct {
	status  int
	header  http.Header
	body    []byte
	elapsed *int64
}

func (p *pagePrefetch) store(address string, page prefetchedPage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pages == nil {
		p.pages = make(map[string]prefetchedPage)
	}
	p.pages[address] = page
}

func (p *pagePrefetch) take(req *http.Request) (prefetchedPage, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pages) == 0 || req.Method != http.MethodGet || req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Modified-Since") != "" {
		return prefetchedPage{}, false
	}
	address := req.URL.String()
	page, ok := p.pages[address]
	delete(p.pages, address)
	return page, ok
}

func (p *pagePrefetch) RoundTrip(req *http.Request) (*http.Response, error) {
	page, ok := p.take(req)
	if !ok {
		return p.base.RoundTrip(req)
	}
	if timing := httpTimingFrom(req.Context()); timing != nil {
		timing.replay(page.elapsed)
	}
	return &http.Response{
		Status:        http.StatusText(page.status),
		StatusCode:    page.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        page.header,
		Body:          io.NopCloser(bytes.NewReader(page.body)),
		ContentLength: int64(len(page.body)),
		Request:       req,
	}, nil
}
