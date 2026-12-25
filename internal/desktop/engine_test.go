package desktop

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestEngineStartsBrowserOnlyWhenNeeded(t *testing.T) {
	browser := os.Getenv("SEO_AUDITOR_BROWSER")
	if browser == "" {
		t.Skip("SEO_AUDITOR_BROWSER не задано")
	}
	usual := engineIdleTimeout
	engineIdleTimeout = 300 * time.Millisecond
	defer func() { engineIdleTimeout = usual }()
	engine, err := StartEngine(browser, filepath.Join(t.TempDir(), "профіль"))
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	alive := func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		return engine.running()
	}
	version := func() {
		t.Helper()
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Minute}
		response, err := client.Get(engine.URL() + "/json/version")
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("браузер не відповів: %v", err)
		}
		_ = response.Body.Close()
	}
	if alive() {
		t.Fatal("браузер запущено без потреби")
	}
	version()
	if !alive() {
		t.Fatal("браузер не працює")
	}
	// Після падіння браузера наступна сторінка має отримати новий.
	engine.mu.Lock()
	_ = engine.command.Process.Kill()
	<-engine.exited
	engine.mu.Unlock()
	version()
	for deadline := time.Now().Add(10 * time.Second); alive(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("браузер не закрився після простою")
		}
	}
	version()
	engine.Close()
	if alive() {
		t.Fatal("браузер лишився після закриття програми")
	}
	if _, err = http.Get(engine.URL() + "/json/version"); err == nil {
		t.Fatal("порт браузера лишився відкритим")
	}
}

func TestEngineReportsBrokenBrowser(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "missing-browser")
	engine, err := StartEngine(broken, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	started := time.Now()
	if _, err = http.Get(engine.URL() + "/json/version"); err == nil {
		t.Fatal("браузера немає, а відповідь є")
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("помилку видно не одразу")
	}
}
