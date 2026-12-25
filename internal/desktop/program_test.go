package desktop

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProgramAsksApplicationAboutRunningAudit(t *testing.T) {
	answers := []string{`busy`, `{"status":"ready","audit_running":true}`, `{"status":"ready","audit_running":false}`}
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if answers[asked] == "busy" {
			w.WriteHeader(http.StatusTooManyRequests)
		}
		_, _ = w.Write([]byte(answers[asked]))
		asked++
	}))
	defer server.Close()
	p := &program{address: server.URL}
	if p.auditIsRunning() || asked != 0 {
		t.Fatal("застосунок ще не працює, а його вже питають")
	}
	p.ready.Store(true)
	if !p.auditIsRunning() || asked != 2 {
		t.Fatalf("аудит не помічено, запитів: %d", asked)
	}
	if p.auditIsRunning() {
		t.Fatal("аудит завершено, а програма чекає")
	}
}
