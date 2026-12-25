package desktop

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDoorwayHandsPortOverWithoutLostRequests(t *testing.T) {
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	door, err := OpenDoorway(port)
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + localAddress(port)
	ask := func(path string) (int, string) {
		t.Helper()
		response, err := http.Get(address + path)
		if err != nil {
			t.Errorf("запит втрачено: %v", err)
			return 0, ""
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	if status, body := ask("/"); status != http.StatusOK || !strings.Contains(body, `id="step"`) {
		t.Fatalf("сторінка запуску: %d", status)
	}
	door.Say("Відкриваємо базу даних…")
	if status, body := ask("/readyz"); status != http.StatusServiceUnavailable || !strings.Contains(body, "Відкриваємо базу даних…") {
		t.Fatalf("стан запуску: %d %s", status, body)
	}

	// Сторінка опитує готовність безперервно: під час передачі порту не має зникнути жоден запит.
	stop, ready := make(chan struct{}), make(chan struct{})
	var clients sync.WaitGroup
	var once sync.Once
	for range 4 {
		clients.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if status, _ := ask("/readyz"); status == http.StatusOK {
					once.Do(func() { close(ready) })
				}
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	listener, err := door.HandOver()
	if err != nil {
		t.Fatal(err)
	}
	application := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })}
	go func() { _ = application.Serve(listener) }()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Error("застосунок не отримав порт")
	}
	close(stop)
	clients.Wait()
	_ = application.Close()
}
