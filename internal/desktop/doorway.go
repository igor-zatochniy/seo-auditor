package desktop

import (
	_ "embed"
	"encoding/json"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

//go:embed start.html
var startPage []byte

// Doorway показує сторінку запуску, доки готується база, а потім без розриву віддає той самий
// порт застосунку. Тому вікно відкривається одразу й ніколи не бачить помилки з'єднання.
type Doorway struct {
	listener *net.TCPListener
	step     atomic.Pointer[string]
	leaving  atomic.Bool
	stopped  chan struct{}
}

func OpenDoorway(port int) (*Doorway, error) {
	listener, err := net.Listen("tcp4", localAddress(port))
	if err != nil {
		return nil, err
	}
	d := &Doorway{listener: listener.(*net.TCPListener), stopped: make(chan struct{})}
	d.Say("Запускаємо програму…")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(startPage)
	})
	// Та сама адреса готовності, що й у застосунку: сторінка чекає, доки замість 503 буде 200.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"step": *d.step.Load()})
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	// Постійне з'єднання лишилося б у старого сервера й після передачі порту.
	server.SetKeepAlivesEnabled(false)
	go func() {
		defer close(d.stopped)
		_ = server.Serve(sharedListener{d})
	}()
	return d, nil
}

// Say змінює підпис під індикатором на сторінці запуску.
func (d *Doorway) Say(step string) { d.step.Store(&step) }

// HandOver зупиняє сторінку запуску й повертає порт. Нові з'єднання тим часом чекають у черзі.
func (d *Doorway) HandOver() (net.Listener, error) {
	d.leaving.Store(true)
	if err := d.listener.SetDeadline(time.Now()); err != nil {
		return nil, err
	}
	<-d.stopped
	return d.listener, d.listener.SetDeadline(time.Time{})
}

// sharedListener не дає серверу сторінки запуску закрити порт, який ще знадобиться.
type sharedListener struct{ *Doorway }

func (l sharedListener) Accept() (net.Conn, error) {
	connection, err := l.listener.Accept()
	if err != nil && l.leaving.Load() {
		return nil, net.ErrClosed
	}
	return connection, err
}

func (l sharedListener) Addr() net.Addr { return l.listener.Addr() }
func (sharedListener) Close() error     { return nil }
