package main

import (
	"log/slog"
	"runtime/debug"
	"time"

	appconfig "github.com/igor-zatochniy/seo-auditor/internal/config"
)

const (
	maxSpeedWorkers  = 16
	maxSpeedInterval = 20 * time.Millisecond
	// Без ліміту контейнера орієнтуємось на ліміт із docker-compose.yml.
	assumedMemoryLimit = int64(1 << 30)
)

// withCrawlSpeed готує налаштування одного запуску. У режимі max WORKERS,
// MAX_CONCURRENT_PER_HOST і RATE_LIMIT_INTERVAL стають стартовими, а реальний
// темп підбирає hostPolicyManager за відповідями сайту.
func withCrawlSpeed(cfg Config) Config {
	if cfg.CrawlSpeed != appconfig.CrawlSpeedMax {
		return cfg
	}
	parallel := max(cfg.Workers, speedWorkers(availableMemory(), cfg))
	// Сторінки з JavaScript відкриває один браузер, тому вони йдуть по черзі. Темп
	// решти запитів той самий: із паузами між файлами сторінка вантажилася б хвилину.
	if !cfg.RenderJavaScript {
		cfg.Workers = parallel
	}
	cfg.MaxConcurrentPerHost = max(cfg.MaxConcurrentPerHost, parallel)
	cfg.RateLimitInterval = min(cfg.RateLimitInterval, maxSpeedInterval)
	cfg.AdaptiveConcurrency = true
	return cfg
}

func speedWorkers(memoryLimit int64, cfg Config) int {
	return int(min(pagesInMemory(memoryLimit, cfg), maxSpeedWorkers))
}

// pagesInMemory лишає місце для найгіршого випадку: усі сторінки одночасно
// містять HTML-token максимального розміру.
func pagesInMemory(memoryLimit int64, cfg Config) int64 {
	token := min(cfg.MaxHTMLBodyBytes, cfg.MaxHTMLTokenBytes)
	if token <= 0 {
		return int64(max(cfg.Workers, 1))
	}
	return max(memoryLimit/100*65/(token*appconfig.HTMLParserHeapAmplification), 1)
}

// raiseMemoryLimit не дає старому GOMEMLIMIT із .env змушувати GC працювати
// безперервно, коли контейнер уже має більше пам'яті.
func raiseMemoryLimit(cfg Config) {
	if cfg.CrawlSpeed != appconfig.CrawlSpeedMax {
		return
	}
	current := debug.SetMemoryLimit(-1)
	if target := availableMemory() / 4 * 3; target > current {
		debug.SetMemoryLimit(target)
		slog.Info("GOMEMLIMIT збільшено відповідно до пам'яті контейнера", "bytes", target, "previous", current)
	}
}
