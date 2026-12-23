package config

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultHTTPMaxRetries            = 2
	DefaultDBMaxRetries              = 2
	MaxRetryAttempts                 = 5
	DefaultRetryBaseDelay            = 200 * time.Millisecond
	DefaultRetryMaxDelay             = 2 * time.Second
	DefaultHTTPAttemptTimeout        = 5 * time.Second
	DefaultHTTPTotalTimeout          = 20 * time.Second
	DefaultRobotsAttemptTimeout      = 3 * time.Second
	DefaultRobotsTotalTimeout        = 10 * time.Second
	DefaultDBConnectTimeout          = 5 * time.Second
	DefaultDBMigrationTimeout        = 5 * time.Minute
	DefaultDBFetchTimeout            = 5 * time.Second
	DefaultDBWriteTimeout            = 3 * time.Second
	DefaultStaleRecoveryBatchTimeout = 15 * time.Second
	DefaultReportExportTimeout       = 2 * time.Minute
	DefaultReportRetentionCount      = 100
	MaxReportRetentionCount          = 10_000
	DefaultAuditRunHeartbeatInterval = 30 * time.Second
	DefaultHeartbeatFailureThreshold = 3
	MaxHeartbeatFailureThreshold     = 10
	DefaultStaleRunThreshold         = 5 * time.Minute
	DefaultTargetLeaseDuration       = 2 * time.Minute
	DefaultTargetFingerprintKeyID    = "default"
	MinFingerprintKeyLen             = 32
	MaxWorkerInstanceIDLen           = 128
	DefaultWorkers                   = 2
	DefaultURLBatchSize              = 100
	DefaultShutdownTimeout           = 25 * time.Second
	DefaultFinalizationTimeout       = 30 * time.Second
	DefaultStopGracePeriod           = 65 * time.Second
	MinStopGraceMargin               = 5 * time.Second
	MaxURLBatchSize                  = 10_000
	MaxWorkers                       = 32
	DefaultMaxHTMLBodyBytes          = int64(8 * 1024 * 1024)
	MaxHTMLBodyBytes                 = int64(8 * 1024 * 1024)
	DefaultMaxHTMLTokenBytes         = int64(5 * 1024 * 1024)
	MaxHTMLTokenBytes                = int64(8 * 1024 * 1024)
	MaxEstimatedHTMLParserHeapBytes  = int64(96 * 1024 * 1024)
	HTMLParserHeapAmplification      = int64(8)

	DefaultMaxConcurrentPerHost = 2
	MaxPerHostConcurrency       = 16
	DefaultRobotsCacheTTL       = time.Hour
	MaxRobotsCacheTTL           = 24 * time.Hour
)

var (
	RunIDPattern            = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	fingerprintKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
	workerInstanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

const (
	// CrawlSpeedMax розганяє обхід, доки сайт встигає відповідати.
	CrawlSpeedMax = "max"
	// CrawlSpeedCareful тримається меж WORKERS, MAX_CONCURRENT_PER_HOST і RATE_LIMIT_INTERVAL.
	CrawlSpeedCareful = "careful"
)

func ValidCrawlSpeed(value string) bool {
	return value == CrawlSpeedMax || value == CrawlSpeedCareful
}

type Config struct {
	CrUXAPIKey                string
	EgressGuardRequired       bool
	DiscoverRenderedLinks     bool
	ConditionalRequests       bool
	RenderJavaScript          bool
	RenderBrowserURL          string
	RenderTimeout             time.Duration
	RunID                     string
	WorkerInstanceID          string
	OwnerGeneration           int64
	TargetFingerprintKey      []byte
	TargetFingerprintKeyID    string
	LogLevel                  slog.Level
	Workers                   int
	DatabaseURL               string
	HTTPAttemptTimeout        time.Duration
	HTTPTotalTimeout          time.Duration
	RobotsAttemptTimeout      time.Duration
	RobotsTotalTimeout        time.Duration
	DBConnectTimeout          time.Duration
	DBMigrationTimeout        time.Duration
	DBFetchTimeout            time.Duration
	DBWriteTimeout            time.Duration
	StaleRecoveryBatchTimeout time.Duration
	ReportExportTimeout       time.Duration
	ReportRetentionCount      int
	AuditRunHeartbeatInterval time.Duration
	HeartbeatFailureThreshold int
	StaleRunThreshold         time.Duration
	TargetLeaseDuration       time.Duration
	ShutdownTimeout           time.Duration
	FinalizationTimeout       time.Duration
	StopGracePeriod           time.Duration
	URLBatchSize              int
	MaxHTMLBodyBytes          int64
	MaxHTMLTokenBytes         int64
	AllowPrivateTargets       bool
	RateLimitInterval         time.Duration
	MaxConcurrentPerHost      int
	CrawlSpeed                string
	// AdaptiveConcurrency вмикає підбір темпу для одного запуску; не є змінною середовища.
	AdaptiveConcurrency bool
	RobotsCacheTTL      time.Duration
	HTTPMaxRetries      int
	DBMaxRetries        int
	RetryBaseDelay      time.Duration
	RetryMaxDelay       time.Duration
}

func Load() (Config, error) {
	workers, err := intFromEnv("WORKERS", DefaultWorkers, 1, MaxWorkers)
	if err != nil {
		return Config{}, err
	}
	httpAttemptTimeout, err := durationFromEnv("HTTP_ATTEMPT_TIMEOUT", DefaultHTTPAttemptTimeout)
	if err != nil {
		return Config{}, err
	}
	httpTotalTimeout, err := durationFromEnv("HTTP_TOTAL_TIMEOUT", DefaultHTTPTotalTimeout)
	if err != nil {
		return Config{}, err
	}
	if httpAttemptTimeout > httpTotalTimeout {
		return Config{}, fmt.Errorf("HTTP_ATTEMPT_TIMEOUT must not exceed HTTP_TOTAL_TIMEOUT")
	}
	robotsAttemptTimeout, err := durationFromEnv("ROBOTS_ATTEMPT_TIMEOUT", DefaultRobotsAttemptTimeout)
	if err != nil {
		return Config{}, err
	}
	robotsTotalTimeout, err := durationFromEnv("ROBOTS_TOTAL_TIMEOUT", DefaultRobotsTotalTimeout)
	if err != nil {
		return Config{}, err
	}
	if robotsAttemptTimeout > robotsTotalTimeout {
		return Config{}, fmt.Errorf("ROBOTS_ATTEMPT_TIMEOUT must not exceed ROBOTS_TOTAL_TIMEOUT")
	}
	dbConnectTimeout, err := durationFromEnv("DB_CONNECT_TIMEOUT", DefaultDBConnectTimeout)
	if err != nil {
		return Config{}, err
	}
	dbMigrationTimeout, err := durationFromEnv("DB_MIGRATION_TIMEOUT", DefaultDBMigrationTimeout)
	if err != nil {
		return Config{}, err
	}
	dbFetchTimeout, err := durationFromEnv("DB_FETCH_TIMEOUT", DefaultDBFetchTimeout)
	if err != nil {
		return Config{}, err
	}
	dbWriteTimeout, err := durationFromEnv("DB_WRITE_TIMEOUT", DefaultDBWriteTimeout)
	if err != nil {
		return Config{}, err
	}
	staleRecoveryBatchTimeout, err := durationFromEnv(
		"STALE_RECOVERY_BATCH_TIMEOUT",
		DefaultStaleRecoveryBatchTimeout,
	)
	if err != nil {
		return Config{}, err
	}
	if staleRecoveryBatchTimeout < dbWriteTimeout {
		return Config{}, fmt.Errorf("STALE_RECOVERY_BATCH_TIMEOUT must not be lower than DB_WRITE_TIMEOUT")
	}
	reportExportTimeout, err := durationFromEnv("REPORT_EXPORT_TIMEOUT", DefaultReportExportTimeout)
	if err != nil {
		return Config{}, err
	}
	reportRetentionCount, err := intFromEnv(
		"REPORT_RETENTION_COUNT",
		DefaultReportRetentionCount,
		1,
		MaxReportRetentionCount,
	)
	if err != nil {
		return Config{}, err
	}
	auditRunHeartbeatInterval, err := durationFromEnv("AUDIT_RUN_HEARTBEAT_INTERVAL", DefaultAuditRunHeartbeatInterval)
	if err != nil {
		return Config{}, err
	}
	heartbeatFailureThreshold, err := intFromEnv(
		"HEARTBEAT_FAILURE_THRESHOLD",
		DefaultHeartbeatFailureThreshold,
		1,
		MaxHeartbeatFailureThreshold,
	)
	if err != nil {
		return Config{}, err
	}
	staleRunThreshold, err := durationFromEnv("STALE_RUN_THRESHOLD", DefaultStaleRunThreshold)
	if err != nil {
		return Config{}, err
	}
	if auditRunHeartbeatInterval >= staleRunThreshold {
		return Config{}, fmt.Errorf("AUDIT_RUN_HEARTBEAT_INTERVAL must be lower than STALE_RUN_THRESHOLD")
	}
	if time.Duration(heartbeatFailureThreshold)*auditRunHeartbeatInterval >= staleRunThreshold {
		return Config{}, fmt.Errorf(
			"HEARTBEAT_FAILURE_THRESHOLD multiplied by AUDIT_RUN_HEARTBEAT_INTERVAL must be lower than STALE_RUN_THRESHOLD",
		)
	}
	targetLeaseDuration, err := durationFromEnv("TARGET_LEASE_DURATION", DefaultTargetLeaseDuration)
	if err != nil {
		return Config{}, err
	}
	if targetLeaseDuration <= auditRunHeartbeatInterval {
		return Config{}, fmt.Errorf("TARGET_LEASE_DURATION must be greater than AUDIT_RUN_HEARTBEAT_INTERVAL")
	}
	if targetLeaseDuration <= robotsTotalTimeout+httpTotalTimeout {
		return Config{}, fmt.Errorf("TARGET_LEASE_DURATION must exceed ROBOTS_TOTAL_TIMEOUT plus HTTP_TOTAL_TIMEOUT")
	}
	shutdownTimeout, err := durationFromEnv("SHUTDOWN_TIMEOUT", DefaultShutdownTimeout)
	if err != nil {
		return Config{}, err
	}
	finalizationTimeout, err := durationFromEnv("FINALIZATION_TIMEOUT", DefaultFinalizationTimeout)
	if err != nil {
		return Config{}, err
	}
	stopGracePeriod, err := durationFromEnv("STOP_GRACE_PERIOD", DefaultStopGracePeriod)
	if err != nil {
		return Config{}, err
	}
	if stopGracePeriod < shutdownTimeout ||
		stopGracePeriod-shutdownTimeout < finalizationTimeout ||
		stopGracePeriod-shutdownTimeout-finalizationTimeout < MinStopGraceMargin {
		return Config{}, fmt.Errorf(
			"STOP_GRACE_PERIOD must cover SHUTDOWN_TIMEOUT plus FINALIZATION_TIMEOUT and at least %s of margin",
			MinStopGraceMargin,
		)
	}
	urlBatchSize, err := intFromEnv("URL_BATCH_SIZE", DefaultURLBatchSize, 1, MaxURLBatchSize)
	if err != nil {
		return Config{}, err
	}
	maxHTMLBodyBytes, err := int64FromEnv("MAX_HTML_BODY_BYTES", DefaultMaxHTMLBodyBytes, 1024, MaxHTMLBodyBytes)
	if err != nil {
		return Config{}, err
	}
	maxHTMLTokenBytes, err := int64FromEnv(
		"MAX_HTML_TOKEN_BYTES",
		DefaultMaxHTMLTokenBytes,
		1024,
		MaxHTMLTokenBytes,
	)
	if err != nil {
		return Config{}, err
	}
	if err := validateHTMLParserHeapBudget(workers, maxHTMLBodyBytes, maxHTMLTokenBytes); err != nil {
		return Config{}, err
	}
	allowPrivateTargets, err := boolFromEnv("ALLOW_PRIVATE_TARGETS", false)
	if err != nil {
		return Config{}, err
	}
	rateLimitInterval, err := durationFromEnv("RATE_LIMIT_INTERVAL", 250*time.Millisecond)
	if err != nil {
		return Config{}, err
	}
	if rateLimitInterval >= httpTotalTimeout {
		return Config{}, fmt.Errorf("RATE_LIMIT_INTERVAL must be lower than HTTP_TOTAL_TIMEOUT")
	}
	if rateLimitInterval >= robotsTotalTimeout {
		return Config{}, fmt.Errorf("RATE_LIMIT_INTERVAL must be lower than ROBOTS_TOTAL_TIMEOUT")
	}
	crawlSpeed := strings.TrimSpace(os.Getenv("CRAWL_SPEED"))
	if crawlSpeed == "" {
		crawlSpeed = CrawlSpeedMax
	}
	if !ValidCrawlSpeed(crawlSpeed) {
		return Config{}, fmt.Errorf("CRAWL_SPEED must be %s or %s", CrawlSpeedMax, CrawlSpeedCareful)
	}
	maxConcurrentPerHost, err := intFromEnv("MAX_CONCURRENT_PER_HOST", DefaultMaxConcurrentPerHost, 1, MaxPerHostConcurrency)
	if err != nil {
		return Config{}, err
	}
	robotsCacheTTL, err := durationFromEnv("ROBOTS_CACHE_TTL", DefaultRobotsCacheTTL)
	if err != nil {
		return Config{}, err
	}
	if robotsCacheTTL > MaxRobotsCacheTTL {
		return Config{}, fmt.Errorf("ROBOTS_CACHE_TTL must not exceed %s", MaxRobotsCacheTTL)
	}
	httpMaxRetries, err := intFromEnv("HTTP_MAX_RETRIES", DefaultHTTPMaxRetries, 0, MaxRetryAttempts)
	if err != nil {
		return Config{}, err
	}
	dbMaxRetries, err := intFromEnv("DB_MAX_RETRIES", DefaultDBMaxRetries, 0, MaxRetryAttempts)
	if err != nil {
		return Config{}, err
	}
	retryBaseDelay, err := durationFromEnv("RETRY_BASE_DELAY", DefaultRetryBaseDelay)
	if err != nil {
		return Config{}, err
	}
	retryMaxDelay, err := durationFromEnv("RETRY_MAX_DELAY", DefaultRetryMaxDelay)
	if err != nil {
		return Config{}, err
	}
	if retryBaseDelay > retryMaxDelay {
		return Config{}, fmt.Errorf("RETRY_BASE_DELAY must not exceed RETRY_MAX_DELAY")
	}
	if retryMaxDelay >= httpTotalTimeout {
		return Config{}, fmt.Errorf("RETRY_MAX_DELAY must be lower than HTTP_TOTAL_TIMEOUT")
	}
	if retryMaxDelay >= robotsTotalTimeout {
		return Config{}, fmt.Errorf("RETRY_MAX_DELAY must be lower than ROBOTS_TOTAL_TIMEOUT")
	}
	logLevel, err := logLevelFromEnv("LOG_LEVEL", slog.LevelInfo)
	if err != nil {
		return Config{}, err
	}

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}
	targetFingerprintKey, err := targetFingerprintKeyFromEnv()
	if err != nil {
		return Config{}, err
	}
	targetFingerprintKeyID, err := targetFingerprintKeyIDFromEnv()
	if err != nil {
		return Config{}, err
	}
	runID, err := runIDFromEnv()
	if err != nil {
		return Config{}, err
	}
	workerInstanceID, err := workerInstanceIDFromEnv(runID)
	if err != nil {
		return Config{}, err
	}

	egressGuardRequired, err := boolFromEnv("EGRESS_GUARD_REQUIRED", false)
	if err != nil {
		return Config{}, err
	}
	renderURL := strings.TrimSpace(os.Getenv("RENDER_BROWSER_URL"))
	renderEnabled, err := boolFromEnv("RENDER_JAVASCRIPT", false)
	if err != nil {
		return Config{}, err
	}
	renderTimeout, err := durationFromEnv("RENDER_TIMEOUT", 30*time.Second)
	if err != nil {
		return Config{}, err
	}
	if renderTimeout < 5*time.Second || renderTimeout > time.Minute {
		return Config{}, fmt.Errorf("RENDER_TIMEOUT must be between 5s and 1m")
	}
	if renderEnabled && renderURL == "" {
		return Config{}, fmt.Errorf("RENDER_BROWSER_URL is required for JavaScript rendering")
	}
	return Config{
		CrUXAPIKey:                strings.TrimSpace(os.Getenv("CRUX_API_KEY")),
		EgressGuardRequired:       egressGuardRequired,
		RenderJavaScript:          renderEnabled,
		RenderBrowserURL:          renderURL,
		RenderTimeout:             renderTimeout,
		RunID:                     runID,
		WorkerInstanceID:          workerInstanceID,
		TargetFingerprintKey:      targetFingerprintKey,
		TargetFingerprintKeyID:    targetFingerprintKeyID,
		LogLevel:                  logLevel,
		Workers:                   workers,
		DatabaseURL:               databaseURL,
		HTTPAttemptTimeout:        httpAttemptTimeout,
		HTTPTotalTimeout:          httpTotalTimeout,
		RobotsAttemptTimeout:      robotsAttemptTimeout,
		RobotsTotalTimeout:        robotsTotalTimeout,
		DBConnectTimeout:          dbConnectTimeout,
		DBMigrationTimeout:        dbMigrationTimeout,
		DBFetchTimeout:            dbFetchTimeout,
		DBWriteTimeout:            dbWriteTimeout,
		StaleRecoveryBatchTimeout: staleRecoveryBatchTimeout,
		ReportExportTimeout:       reportExportTimeout,
		ReportRetentionCount:      reportRetentionCount,
		AuditRunHeartbeatInterval: auditRunHeartbeatInterval,
		HeartbeatFailureThreshold: heartbeatFailureThreshold,
		StaleRunThreshold:         staleRunThreshold,
		TargetLeaseDuration:       targetLeaseDuration,
		ShutdownTimeout:           shutdownTimeout,
		FinalizationTimeout:       finalizationTimeout,
		StopGracePeriod:           stopGracePeriod,
		URLBatchSize:              urlBatchSize,
		MaxHTMLBodyBytes:          maxHTMLBodyBytes,
		MaxHTMLTokenBytes:         maxHTMLTokenBytes,
		AllowPrivateTargets:       allowPrivateTargets,
		RateLimitInterval:         rateLimitInterval,
		MaxConcurrentPerHost:      maxConcurrentPerHost,
		CrawlSpeed:                crawlSpeed,
		RobotsCacheTTL:            robotsCacheTTL,
		HTTPMaxRetries:            httpMaxRetries,
		DBMaxRetries:              dbMaxRetries,
		RetryBaseDelay:            retryBaseDelay,
		RetryMaxDelay:             retryMaxDelay,
	}, nil
}

func validateHTMLParserHeapBudget(workers int, maxBodyBytes, maxTokenBytes int64) error {
	effectiveTokenBytes := min(maxBodyBytes, maxTokenBytes)
	if effectiveTokenBytes <= 0 {
		return fmt.Errorf("effective HTML token limit must be positive")
	}
	maxWorkersForHeap := MaxEstimatedHTMLParserHeapBytes /
		(effectiveTokenBytes * HTMLParserHeapAmplification)
	if int64(workers) > maxWorkersForHeap {
		return fmt.Errorf(
			"estimated HTML parser heap for WORKERS=%d and MAX_HTML_TOKEN_BYTES=%d exceeds %d bytes",
			workers,
			maxTokenBytes,
			MaxEstimatedHTMLParserHeapBytes,
		)
	}
	return nil
}

func targetFingerprintKeyFromEnv() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("TARGET_FINGERPRINT_KEY"))
	if raw == "" {
		return nil, fmt.Errorf("TARGET_FINGERPRINT_KEY is required")
	}
	if len([]byte(raw)) < MinFingerprintKeyLen {
		return nil, fmt.Errorf("TARGET_FINGERPRINT_KEY must be at least %d bytes", MinFingerprintKeyLen)
	}
	return []byte(raw), nil
}

func targetFingerprintKeyIDFromEnv() (string, error) {
	raw := strings.TrimSpace(os.Getenv("TARGET_FINGERPRINT_KEY_ID"))
	if raw == "" {
		return DefaultTargetFingerprintKeyID, nil
	}
	if !fingerprintKeyIDPattern.MatchString(raw) {
		return "", fmt.Errorf("TARGET_FINGERPRINT_KEY_ID must be 1-32 characters and contain only letters, digits, dots, dashes or underscores")
	}
	return raw, nil
}

func workerInstanceIDFromEnv(runID string) (string, error) {
	raw := strings.TrimSpace(os.Getenv("WORKER_INSTANCE_ID"))
	if raw == "" {
		return defaultWorkerInstanceID(runID), nil
	}
	if !workerInstanceIDPattern.MatchString(raw) {
		return "", fmt.Errorf("WORKER_INSTANCE_ID must be 1-%d characters and contain only letters, digits, dots, dashes, colons or underscores", MaxWorkerInstanceIDLen)
	}
	return raw, nil
}

func defaultWorkerInstanceID(runID string) string {
	hostname, err := os.Hostname()
	if err != nil || strings.TrimSpace(hostname) == "" {
		hostname = "unknown-host"
	}
	runSuffix := runID
	if len(runSuffix) > 8 {
		runSuffix = runSuffix[:8]
	}
	value := fmt.Sprintf("%s-p%d-%s", sanitizeWorkerInstanceIDPart(hostname), os.Getpid(), runSuffix)
	if len(value) > MaxWorkerInstanceIDLen {
		return value[:MaxWorkerInstanceIDLen]
	}
	return value
}

func sanitizeWorkerInstanceIDPart(value string) string {
	var builder strings.Builder
	builder.Grow(len(value))
	lastDash := false
	for _, r := range strings.TrimSpace(value) {
		allowed := r >= 'a' && r <= 'z' ||
			r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == ':' || r == '-'
		if allowed {
			builder.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			builder.WriteByte('-')
			lastDash = true
		}
	}
	sanitized := strings.Trim(builder.String(), "-")
	if sanitized == "" {
		return "worker"
	}
	return sanitized
}

func intFromEnv(name string, fallback, minValue, maxValue int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minValue, maxValue)
	}
	return value, nil
}

func int64FromEnv(name string, fallback, minValue, maxValue int64) (int64, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < minValue || value > maxValue {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minValue, maxValue)
	}
	return value, nil
}

func durationFromEnv(name string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive Go duration", name)
	}
	return value, nil
}

func boolFromEnv(name string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return value, nil
}

func logLevelFromEnv(name string, fallback slog.Level) (slog.Level, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback, nil
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(raw)); err != nil {
		return 0, fmt.Errorf("%s must be one of DEBUG, INFO, WARN or ERROR", name)
	}
	return level, nil
}

func runIDFromEnv() (string, error) {
	if raw := strings.TrimSpace(os.Getenv("RUN_ID")); raw != "" {
		if !RunIDPattern.MatchString(raw) {
			return "", fmt.Errorf("RUN_ID must be a canonical UUID")
		}
		return strings.ToLower(raw), nil
	}

	randomBytes := make([]byte, 16)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", fmt.Errorf("generate run ID: %w", err)
	}
	randomBytes[6] = (randomBytes[6] & 0x0f) | 0x40
	randomBytes[8] = (randomBytes[8] & 0x3f) | 0x80

	return fmt.Sprintf(
		"%x-%x-%x-%x-%x",
		randomBytes[0:4],
		randomBytes[4:6],
		randomBytes[6:8],
		randomBytes[8:10],
		randomBytes[10:16],
	), nil
}
