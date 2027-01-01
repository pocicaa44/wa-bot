package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultStickerQuality             = 90
	DefaultStickerSize                = 512
	DefaultMaxMediaSizeMB             = 20
	DefaultMaxMediaBytes              = DefaultMaxMediaSizeMB * 1024 * 1024
	DefaultMaxMediaDurationSec        = 180
	DefaultMaxVideoBytes              = DefaultMaxMediaBytes
	DefaultMaxAudioInputBytes         = DefaultMaxMediaBytes
	DefaultMaxStickerSize             = 1024 * 1024
	DefaultMaxAnimatedStickerBytes    = 500_000
	DefaultMaxSoundWebPBytes          = 500_000
	DefaultMaxSoundAudioBytes         = 950_000
	DefaultPendingMediaTTL            = 2 * time.Minute
	DefaultMediaWorkers               = 1
	DefaultMaxConcurrentFFmpeg        = DefaultMediaWorkers
	DefaultMediaQueueMaxSize          = 16
	DefaultFFmpegThreads              = 2
	DefaultIncomingQueueMaxSize       = 128
	DefaultMessageSendDelayMs         = 1500
	DefaultMessageSendJitterMs        = 500
	DefaultMessageQueueMaxSize        = 100
	DefaultMessageSendWorkers         = 1
	DefaultMessageMaxRetries          = 3
	DefaultResourceMonitorEnabled     = true
	DefaultResourceLogIntervalSeconds = 60
	termuxFFmpegPath                  = "/data/data/com.termux/files/usr/bin/ffmpeg"
	termuxFFprobePath                 = "/data/data/com.termux/files/usr/bin/ffprobe"
)

type Config struct {
	RootDir                  string
	AuthMethod               string
	PhoneNumber              string
	SessionDir               string
	SessionDBPath            string
	DataDir                  string
	TmpDir                   string
	SeenJIDsFile             string
	StickerQuality           int
	StickerSize              int
	StickerFit               string
	PackName                 string
	PackPublisher            string
	MaxChatsPerMinute        int
	MaxConcurrentChats       int
	IncomingQueueMaxSize     int
	MediaWorkers             int
	MaxConcurrentFFmpeg      int
	MediaQueueMaxSize        int
	FFmpegThreads            int
	MaxMediaSizeMB           int
	MaxMediaBytes            int64
	MaxMediaDurationSec      int
	MaxVideoBytes            int64
	MaxAudioInputBytes       int64
	MaxStickerBytes          int64
	MaxAnimatedStickerBytes  int64
	MaxSoundStickerWebPBytes int64
	MaxSoundStickerAudioSize int64
	PendingMediaTTL          time.Duration
	MessageSendDelay         time.Duration
	MessageSendJitter        time.Duration
	MessageQueueMaxSize      int
	MessageSendWorkers       int
	MessageMaxRetries        int
	ResourceMonitorEnabled   bool
	ResourceLogInterval      time.Duration
	GoMemoryLimitMB          int64
	ChatRetention            time.Duration
	CleanupInterval          time.Duration
	FFmpegPath               string
	FFprobePath              string
	RembgAPIURL              string
	RembgPath                string
	WALogLevel               string
}

func Load(rootDir string) Config {
	if rootDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			rootDir = "."
		} else {
			rootDir = wd
		}
	}
	absRoot, err := filepath.Abs(rootDir)
	if err == nil {
		rootDir = absRoot
	}

	loadDotEnv(filepath.Join(rootDir, ".env"))

	sessionDir := filepath.Join(rootDir, "auth_info")
	dataDir := filepath.Join(rootDir, "data")
	tmpDir := filepath.Join(rootDir, "tmp")

	sessionDBPath := strings.TrimSpace(os.Getenv("SESSION_DB_PATH"))
	if sessionDBPath == "" {
		sessionDBPath = filepath.Join(sessionDir, "whatsmeow.db")
	}

	ffmpegPath := strings.TrimSpace(os.Getenv("FFMPEG_PATH"))
	if ffmpegPath == "" {
		if _, statErr := os.Stat(termuxFFmpegPath); statErr == nil {
			ffmpegPath = termuxFFmpegPath
		} else {
			ffmpegPath = "ffmpeg"
		}
	}

	ffprobePath := strings.TrimSpace(os.Getenv("FFPROBE_PATH"))
	if ffprobePath == "" {
		if _, statErr := os.Stat(termuxFFprobePath); statErr == nil {
			ffprobePath = termuxFFprobePath
		} else {
			ffprobePath = "ffprobe"
		}
	}

	stickerFit := strings.ToLower(strings.TrimSpace(os.Getenv("STICKER_FIT")))
	switch stickerFit {
	case "crop", "full", "contain", "circle", "fill":
	default:
		stickerFit = "crop"
	}

	mediaWorkers := envPositiveInt("MEDIA_WORKERS", 0)
	if mediaWorkers <= 0 {
		mediaWorkers = envPositiveInt("MAX_CONCURRENT_FFMPEG", DefaultMediaWorkers)
	}
	maxMediaSizeMB := envPositiveInt("MAX_MEDIA_SIZE_MB", DefaultMaxMediaSizeMB)
	maxMediaBytes := int64(maxMediaSizeMB) * 1024 * 1024
	maxMediaDurationSec := envPositiveInt("MAX_MEDIA_DURATION_SECONDS", DefaultMaxMediaDurationSec)
	sendDelayMs := envNonNegativeInt("MESSAGE_SEND_DELAY_MS", DefaultMessageSendDelayMs)
	sendJitterMs := envNonNegativeInt("MESSAGE_SEND_JITTER_MS", DefaultMessageSendJitterMs)
	resIntervalSec := envPositiveInt("RESOURCE_LOG_INTERVAL_SECONDS", DefaultResourceLogIntervalSeconds)

	return Config{
		RootDir:                  rootDir,
		AuthMethod:               strings.ToLower(strings.TrimSpace(os.Getenv("AUTH_METHOD"))),
		PhoneNumber:              strings.TrimSpace(os.Getenv("PHONE_NUMBER")),
		SessionDir:               sessionDir,
		SessionDBPath:            sessionDBPath,
		DataDir:                  dataDir,
		TmpDir:                   tmpDir,
		SeenJIDsFile:             filepath.Join(dataDir, "seen_jids.json"),
		StickerQuality:           DefaultStickerQuality,
		StickerSize:              DefaultStickerSize,
		StickerFit:               stickerFit,
		PackName:                 envString("PACK_NAME", "sm1"),
		PackPublisher:            envString("PACK_PUBLISHER", "@imagoodppl"),
		MaxChatsPerMinute:        envPositiveInt("MAX_CHATS_PER_MINUTE", 20),
		MaxConcurrentChats:       envPositiveInt("MAX_CONCURRENT_CHATS", 4),
		IncomingQueueMaxSize:     envPositiveInt("INCOMING_QUEUE_MAX_SIZE", DefaultIncomingQueueMaxSize),
		MediaWorkers:             mediaWorkers,
		MaxConcurrentFFmpeg:      mediaWorkers,
		MediaQueueMaxSize:        envPositiveInt("MEDIA_QUEUE_MAX_SIZE", DefaultMediaQueueMaxSize),
		FFmpegThreads:            envPositiveInt("FFMPEG_THREADS", DefaultFFmpegThreads),
		MaxMediaSizeMB:           maxMediaSizeMB,
		MaxMediaBytes:            maxMediaBytes,
		MaxMediaDurationSec:      maxMediaDurationSec,
		MaxVideoBytes:            maxMediaBytes,
		MaxAudioInputBytes:       maxMediaBytes,
		MaxStickerBytes:          DefaultMaxStickerSize,
		MaxAnimatedStickerBytes:  DefaultMaxAnimatedStickerBytes,
		MaxSoundStickerWebPBytes: DefaultMaxSoundWebPBytes,
		MaxSoundStickerAudioSize: DefaultMaxSoundAudioBytes,
		PendingMediaTTL:          DefaultPendingMediaTTL,
		MessageSendDelay:         time.Duration(sendDelayMs) * time.Millisecond,
		MessageSendJitter:        time.Duration(sendJitterMs) * time.Millisecond,
		MessageQueueMaxSize:      envPositiveInt("MESSAGE_QUEUE_MAX_SIZE", DefaultMessageQueueMaxSize),
		MessageSendWorkers:       envPositiveInt("MESSAGE_SEND_WORKERS", DefaultMessageSendWorkers),
		MessageMaxRetries:        envNonNegativeInt("MESSAGE_MAX_RETRIES", DefaultMessageMaxRetries),
		ResourceMonitorEnabled:   envBool("RESOURCE_MONITOR_ENABLED", DefaultResourceMonitorEnabled),
		ResourceLogInterval:      time.Duration(resIntervalSec) * time.Second,
		GoMemoryLimitMB:          int64(envNonNegativeInt("GO_MEMORY_LIMIT_MB", 0)),
		ChatRetention:            time.Duration(envPositiveFloat("CHAT_RETENTION_HOURS", 24) * float64(time.Hour)),
		CleanupInterval:          time.Duration(envPositiveFloat("CLEANUP_INTERVAL_MINUTES", 30) * float64(time.Minute)),
		FFmpegPath:               ffmpegPath,
		FFprobePath:              ffprobePath,
		RembgAPIURL:              strings.TrimSpace(os.Getenv("REMBG_API_URL")),
		RembgPath:                strings.TrimSpace(os.Getenv("REMBG_PATH")),
		WALogLevel:               strings.ToUpper(strings.TrimSpace(os.Getenv("WA_LOG_LEVEL"))),
	}
}

func EnsureDir(dirPath string) error {
	return os.MkdirAll(dirPath, 0o755)
}

// CleanTmpDir removes leftover temporary conversion files from prior runs without deleting the directory itself.
func CleanTmpDir(tmpDir string) int {
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if err := os.Remove(filepath.Join(tmpDir, entry.Name())); err == nil {
			removed++
		}
	}
	return removed
}

func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}

func envString(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envPositiveInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envNonNegativeInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if raw == "" {
		return fallback
	}
	switch raw {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func envPositiveFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
