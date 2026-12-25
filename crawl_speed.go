package main

import (
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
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
	parallel := max(cfg.Workers, speedWorkers(containerMemoryLimit(), cfg))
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

// speedWorkers лишає місце для найгіршого випадку: усі сторінки одночасно
// містять HTML-token максимального розміру.
func speedWorkers(memoryLimit int64, cfg Config) int {
	token := min(cfg.MaxHTMLBodyBytes, cfg.MaxHTMLTokenBytes)
	if token <= 0 {
		return cfg.Workers
	}
	fit := memoryLimit / 100 * 65 / (token * appconfig.HTMLParserHeapAmplification)
	return int(min(max(fit, 1), maxSpeedWorkers))
}

func containerMemoryLimit() int64 {
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// "max" і близьке до MaxInt64 число означають, що ліміту немає.
		if value, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && value > 0 && value < math.MaxInt64/2 {
			return value
		}
	}
	return assumedMemoryLimit
}

// raiseMemoryLimit не дає старому GOMEMLIMIT із .env змушувати GC працювати
// безперервно, коли контейнер уже має більше пам'яті.
func raiseMemoryLimit(cfg Config) {
	if cfg.CrawlSpeed != appconfig.CrawlSpeedMax {
		return
	}
	current := debug.SetMemoryLimit(-1)
	if target := containerMemoryLimit() / 4 * 3; target > current {
		debug.SetMemoryLimit(target)
		slog.Info("GOMEMLIMIT збільшено відповідно до пам'яті контейнера", "bytes", target, "previous", current)
	}
}
