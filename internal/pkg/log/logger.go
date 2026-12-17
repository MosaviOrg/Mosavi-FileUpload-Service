package log

import (
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"sync"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Output formats accepted by InitLogger.
const (
	FormatJSON    = "json"
	FormatConsole = "console"
)

var (
	mu sync.RWMutex
	// base writes lines for callers that log directly (access log, panic recovery, fx); sugar backs the printf-style
	// package functions below (one extra caller frame skipped so the caller is the line that called log.Infof etc.).
	base  *zap.Logger
	sugar *zap.SugaredLogger
)

func init() {
	// Default until the configuration is read: info level, JSON lines on stderr.
	_ = InitLogger("", "")
}

// InitLogger (re)builds the global logger.
//
//   - level: debug / info / warn / error ("" = info)
//   - format: json / console ("" = json); console is meant for local development
//
// Lines go to stderr; ERROR lines (and above) carry a stack trace, other levels do not. An unknown level or format falls
// back to info / json, and the returned error names the value that was ignored (the logger is rebuilt either way).
func InitLogger(level, format string) error {
	l, err := newLogger(level, format, zapcore.Lock(os.Stderr))
	set(l, l.WithOptions(zap.AddCallerSkip(1)).Sugar())
	return err
}

func newLogger(level, format string, w zapcore.WriteSyncer) (*zap.Logger, error) {
	lvl, levelErr := ParseLevel(level)
	enc, formatErr := newEncoder(format)
	l := zap.New(
		zapcore.NewCore(enc, w, zap.NewAtomicLevelAt(lvl)),
		zap.AddCaller(),
		zap.AddStacktrace(zapcore.ErrorLevel),
	)
	if levelErr != nil {
		return l, levelErr
	}
	return l, formatErr
}

// ParseLevel parses a configured log level ("" = info). An unknown value returns info and an error.
func ParseLevel(level string) (zapcore.Level, error) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		return zapcore.InfoLevel, nil
	case "debug":
		return zapcore.DebugLevel, nil
	case "warn", "warning":
		return zapcore.WarnLevel, nil
	case "error":
		return zapcore.ErrorLevel, nil
	default:
		return zapcore.InfoLevel, fmt.Errorf("unknown log level %q, using info", level)
	}
}

func newEncoder(format string) (zapcore.Encoder, error) {
	cfg := zap.NewProductionEncoderConfig()
	cfg.TimeKey = "ts"
	cfg.LevelKey = "level"
	cfg.CallerKey = "caller"
	cfg.MessageKey = "msg"
	cfg.StacktraceKey = "stacktrace"
	cfg.EncodeTime = zapcore.ISO8601TimeEncoder
	cfg.EncodeLevel = zapcore.LowercaseLevelEncoder
	cfg.EncodeCaller = zapcore.ShortCallerEncoder
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", FormatJSON:
		return zapcore.NewJSONEncoder(cfg), nil
	case FormatConsole:
		cfg.EncodeLevel = zapcore.CapitalLevelEncoder
		return zapcore.NewConsoleEncoder(cfg), nil
	default:
		return zapcore.NewJSONEncoder(cfg), fmt.Errorf("unknown log format %q, using json", format)
	}
}

func set(b *zap.Logger, s *zap.SugaredLogger) (*zap.Logger, *zap.SugaredLogger) {
	mu.Lock()
	defer mu.Unlock()
	oldBase, oldSugar := base, sugar
	if oldBase != nil {
		_ = oldBase.Sync()
	}
	base, sugar = b, s
	return oldBase, oldSugar
}

func current() *zap.SugaredLogger {
	mu.RLock()
	defer mu.RUnlock()
	return sugar
}

// Logger returns the global logger for callers that write structured fields themselves (access log, panic recovery,
// fx events). Lines written through it report the caller of the zap method.
func Logger() *zap.Logger {
	mu.RLock()
	defer mu.RUnlock()
	return base
}

// SetLoggerForTest replaces the global logger (only for asserting log content in tests) and returns a restore function.
func SetLoggerForTest(l *zap.SugaredLogger) func() {
	oldBase, oldSugar := set(l.Desugar(), l)
	return func() { set(oldBase, oldSugar) }
}

// Sync flushes buffered log entries (call before the process exits).
func Sync() {
	if l := Logger(); l != nil {
		_ = l.Sync()
	}
}

// noStack never adds zap's own stack trace: Recovered attaches the stack of the panicking goroutine itself.
var noStack = zap.AddStacktrace(zap.LevelEnablerFunc(func(zapcore.Level) bool { return false }))

// Recovered logs a recovered panic at ERROR with the panic value and the stack of the panicking goroutine (call it
// from the deferred function that called recover()).
func Recovered(msg string, recovered interface{}, fields ...zap.Field) {
	fields = append(fields, zap.String("panic", fmt.Sprint(recovered)), zap.ByteString("stacktrace", debug.Stack()))
	Logger().WithOptions(noStack).Error(msg, fields...)
}

func Fatalf(template string, args ...interface{}) {
	current().Fatalf(template, args...)
}

func Fatal(args ...interface{}) {
	current().Fatal(args...)
}

func Error(args ...interface{}) {
	current().Error(args...)
}

func Errorf(template string, args ...interface{}) {
	current().Errorf(template, args...)
}

func Warnf(template string, args ...interface{}) {
	current().Warnf(template, args...)
}

func Warn(args ...interface{}) {
	current().Warn(args...)
}

func Debugf(template string, args ...interface{}) {
	current().Debugf(template, args...)
}

func Debug(args ...interface{}) {
	current().Debug(args...)
}

func Infof(template string, args ...interface{}) {
	current().Infof(template, args...)
}

func Info(args ...interface{}) {
	current().Info(args...)
}

// RedactKey turns an object storage key / file name into a form that may be logged: only the extension is kept (e.g. "*.pdf"), the rest cannot be recovered.
// The v2 download path is the s3Key and holding the key allows downloading, so neither keys nor file names may enter the log as they are.
func RedactKey(key string) string {
	i := strings.LastIndexByte(key, '.')
	if i < 0 || i == len(key)-1 || len(key)-i > 12 || strings.ContainsAny(key[i:], "/?&=") {
		return "*"
	}
	return "*" + key[i:]
}
