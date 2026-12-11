package logger

import (
	"io"
	"os"
	"strings"
	"sync/atomic"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

var (
	// Log is the logger Studio's own logging goes through
	// (logger.Log.Info()...). Its methods read the logger that Init, Use or
	// SetLevel last set, so Use may replace it while other goroutines log
	// (an embedding host's, background services', a test capturing output)
	// without a data race. Before Init or Use it discards everything.
	Log Logger
	// defaultLevel is the default log level
	defaultLevel = zerolog.InfoLevel
)

// current is the logger Log forwards to: nil until Init, Use or SetLevel
// stores one. It is replaced, never changed in place.
var current atomic.Pointer[zerolog.Logger]

// currentLevel tracks the current log level (a zerolog.Level) for runtime
// checks.
var currentLevel atomic.Int32

func init() { currentLevel.Store(int32(zerolog.InfoLevel)) }

// disabled is zerolog's zero Logger, which discards everything.
var disabled zerolog.Logger

// Logger is the type of Log. Each method reads the current logger, so a
// swap by Use is atomic with respect to every log call.
type Logger struct{}

func (Logger) get() *zerolog.Logger {
	if l := current.Load(); l != nil {
		return l
	}
	return &disabled
}

func store(l zerolog.Logger) { current.Store(&l) }

// Logger returns a copy of the current logger, for code that takes a
// zerolog.Logger value and for saving it to restore with Use.
func (Logger) Logger() zerolog.Logger { return *Log.get() }

func (Logger) Trace() *zerolog.Event                        { return Log.get().Trace() }
func (Logger) Debug() *zerolog.Event                        { return Log.get().Debug() }
func (Logger) Info() *zerolog.Event                         { return Log.get().Info() }
func (Logger) Warn() *zerolog.Event                         { return Log.get().Warn() }
func (Logger) Error() *zerolog.Event                        { return Log.get().Error() }
func (Logger) Err(err error) *zerolog.Event                 { return Log.get().Err(err) }
func (Logger) Fatal() *zerolog.Event                        { return Log.get().Fatal() }
func (Logger) Panic() *zerolog.Event                        { return Log.get().Panic() }
func (Logger) WithLevel(level zerolog.Level) *zerolog.Event { return Log.get().WithLevel(level) }
func (Logger) Log() *zerolog.Event                          { return Log.get().Log() }
func (Logger) With() zerolog.Context                        { return Log.get().With() }
func (Logger) GetLevel() zerolog.Level                      { return Log.get().GetLevel() }
func (Logger) Write(p []byte) (int, error)                  { return Log.get().Write(p) }

// LogLevel represents the available log levels
type LogLevel string

const (
	LevelTrace LogLevel = "trace"
	LevelDebug LogLevel = "debug"
	LevelInfo  LogLevel = "info"
	LevelWarn  LogLevel = "warn"
	LevelError LogLevel = "error"
)

// Init initializes the global logger with the specified level
func Init(level string) {
	zerolog.TimeFieldFormat = zerolog.TimeFormatUnix

	// Use console writer for human-readable output
	output := zerolog.ConsoleWriter{
		Out:        os.Stdout,
		TimeFormat: "2006-01-02T15:04:05.000-0700",
		NoColor:    false,
	}

	l := zerolog.New(output).With().Timestamp().Logger().Hook(TraceHook)
	store(l)

	// Set the global zerolog logger so all uses of "github.com/rs/zerolog/log" also use our config
	log.Logger = l

	// Set log level
	SetLevel(level)
	configured.Store(true)
}

// Use makes l the logger Studio's own logging goes through, without touching
// zerolog's global logger or level, which belong to an embedding host.
// It is safe to call while other goroutines log through Log.
func Use(l zerolog.Logger) {
	store(l)
	currentLevel.Store(int32(l.GetLevel()))
	configured.Store(true)
}

// configured: Init or Use has set Log.
var configured atomic.Bool

// Current returns Log once Init or Use has set it, and zerolog's global
// logger before that. Log's zero value discards everything, which suits
// Studio's routine logging in a process that never sets it up (the
// microgateway runs Studio packages without calling Init); what must never
// go unseen, such as a recovered panic, logs through Current instead.
// The configured logger is returned as a copy, so a caller that changes it
// (UpdateContext) does not change Log.
func Current() *zerolog.Logger {
	if configured.Load() {
		l := Log.Logger()
		return &l
	}
	return &log.Logger
}

// SetLevel sets the global log level
func SetLevel(level string) {
	parsedLevel := parseLogLevel(level)
	currentLevel.Store(int32(parsedLevel))
	zerolog.SetGlobalLevel(parsedLevel)
	l := Log.Logger().Level(parsedLevel)
	store(l)
	// Update the global logger as well
	log.Logger = l
}

// GetLevel returns the current log level
func GetLevel() zerolog.Level {
	return zerolog.Level(currentLevel.Load())
}

// IsDebugEnabled returns true if debug logging is enabled
func IsDebugEnabled() bool {
	return GetLevel() <= zerolog.DebugLevel
}

// parseLogLevel converts string to zerolog level
func parseLogLevel(level string) zerolog.Level {
	switch strings.ToLower(level) {
	case "trace":
		return zerolog.TraceLevel
	case "debug":
		return zerolog.DebugLevel
	case "info":
		return zerolog.InfoLevel
	case "warn", "warning":
		return zerolog.WarnLevel
	case "error":
		return zerolog.ErrorLevel
	case "fatal":
		return zerolog.FatalLevel
	case "panic":
		return zerolog.PanicLevel
	default:
		return defaultLevel
	}
}

// GetWriter returns an io.Writer that writes to the logger
func GetWriter() io.Writer {
	return Log
}

// Info logs an info message
func Info(msg string) {
	Log.Info().Msg(msg)
}

// Infof logs a formatted info message
func Infof(format string, args ...interface{}) {
	Log.Info().Msgf(format, args...)
}

// Debug logs a debug message
func Debug(msg string) {
	Log.Debug().Msg(msg)
}

// Debugf logs a formatted debug message
func Debugf(format string, args ...interface{}) {
	Log.Debug().Msgf(format, args...)
}

// Warn logs a warning message
func Warn(msg string) {
	Log.Warn().Msg(msg)
}

// Warnf logs a formatted warning message
func Warnf(format string, args ...interface{}) {
	Log.Warn().Msgf(format, args...)
}

// Error logs an error message
func Error(msg string) {
	Log.Error().Msg(msg)
}

// Errorf logs a formatted error message
func Errorf(format string, args ...interface{}) {
	Log.Error().Msgf(format, args...)
}

// ErrorErr logs an error with an error object
func ErrorErr(msg string, err error) {
	Log.Error().Err(err).Msg(msg)
}

// Fatal logs a fatal message and exits
func Fatal(msg string) {
	Log.Fatal().Msg(msg)
}

// Fatalf logs a formatted fatal message and exits
func Fatalf(format string, args ...interface{}) {
	Log.Fatal().Msgf(format, args...)
}

// FatalErr logs a fatal message with an error and exits
func FatalErr(msg string, err error) {
	Log.Fatal().Err(err).Msg(msg)
}

// With returns a new logger with additional fields
func With() zerolog.Context {
	return Log.With()
}

// WithFields returns a new logger with the given fields
func WithFields(fields map[string]interface{}) zerolog.Logger {
	ctx := Log.With()
	for k, v := range fields {
		ctx = ctx.Interface(k, v)
	}
	return ctx.Logger()
}
