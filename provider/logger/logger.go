/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 */

package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"

	"GADS/common/models"
	"GADS/provider/config"
)

// Levels above slog.LevelError preserving logrus's fatal/panic level strings
// in the log files and the logs stored by the hub.
const (
	LevelFatal = slog.LevelError + 4
	LevelPanic = slog.LevelError + 8
)

type CustomLogger struct {
	logger *slog.Logger
	// Set when the logger also ships its records to the hub
	hub *hubLogHandler
}

var logLevelMapping = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

var ProviderLogger *CustomLogger
var logLevel string

func SetupLogging(level string) {
	logLevel = level

	var err error
	fmt.Printf("Provider will be logging to `%s/provider.log`\n", config.ProviderConfig.ProviderFolder)
	ProviderLogger, err = createCustomLogger(fmt.Sprintf("%s/provider.log", config.ProviderConfig.ProviderFolder), config.ProviderConfig.Nickname, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create custom logger for the provider instance - %s\n", err)
		os.Exit(1)
	}
}

func (l CustomLogger) log(level slog.Level, eventName, message string) {
	l.logger.Log(context.Background(), level, message, "event", eventName)
}

func (l CustomLogger) LogDebug(eventName string, message string) {
	l.log(slog.LevelDebug, eventName, message)
}

func (l CustomLogger) LogInfo(eventName string, message string) {
	l.log(slog.LevelInfo, eventName, message)
}

func (l CustomLogger) LogError(eventName string, message string) {
	l.log(slog.LevelError, eventName, message)
}

func (l CustomLogger) LogWarn(eventName string, message string) {
	l.log(slog.LevelWarn, eventName, message)
}

func (l CustomLogger) LogFatal(eventName string, message string) {
	l.log(LevelFatal, eventName, message)
	if l.hub != nil {
		flushHubLogs()
	}
	os.Exit(1)
}

func (l CustomLogger) LogPanic(eventName string, message string) {
	l.log(LevelPanic, eventName, message)
	if l.hub != nil {
		flushHubLogs()
	}
	panic(message)
}

func (l CustomLogger) LogDebugf(eventName string, format string, args ...any) {
	l.log(slog.LevelDebug, eventName, fmt.Sprintf(format, args...))
}

func (l CustomLogger) LogInfof(eventName string, format string, args ...any) {
	l.log(slog.LevelInfo, eventName, fmt.Sprintf(format, args...))
}

func (l CustomLogger) LogErrorf(eventName string, format string, args ...any) {
	l.log(slog.LevelError, eventName, fmt.Sprintf(format, args...))
}

func (l CustomLogger) LogWarnf(eventName string, format string, args ...any) {
	l.log(slog.LevelWarn, eventName, fmt.Sprintf(format, args...))
}

func (l CustomLogger) LogFatalf(eventName string, format string, args ...any) {
	l.LogFatal(eventName, fmt.Sprintf(format, args...))
}

func (l CustomLogger) LogPanicf(eventName string, format string, args ...any) {
	l.LogPanic(eventName, fmt.Sprintf(format, args...))
}

// CreateCustomLogger creates a device-scoped logger writing JSON to the given
// log file and asynchronously to the hub, which stores it. Device loggers
// do not mirror to stdout so a provider with many devices keeps a readable
// terminal - device logs are available in the log file and through the UI.
func CreateCustomLogger(logFilePath, collection string) (*CustomLogger, error) {
	return createCustomLogger(logFilePath, collection, false)
}

func createCustomLogger(logFilePath, collection string, mirrorStdout bool) (*CustomLogger, error) {
	level, ok := logLevelMapping[logLevel]
	if !ok {
		level = slog.LevelInfo
	}

	// Open the log file
	logFile, err := os.OpenFile(logFilePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		return &CustomLogger{}, fmt.Errorf("Could not set log output - %v", err)
	}

	var out io.Writer = logFile
	if mirrorStdout {
		out = io.MultiWriter(logFile, os.Stdout)
	}

	jsonHandler := slog.NewJSONHandler(out, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.LevelKey {
				if lvl, ok := a.Value.Any().(slog.Level); ok {
					a.Value = slog.StringValue(levelString(lvl))
				}
			}
			return a
		},
	})

	hubHandler := newHubLogHandler(collection, level)

	return &CustomLogger{
		logger: slog.New(multiHandler{jsonHandler, hubHandler}),
		hub:    hubHandler,
	}, nil
}

// levelString maps slog levels to the level strings logrus used, so the
// documents in the `logs` database and the log file format stay unchanged.
func levelString(l slog.Level) string {
	switch {
	case l >= LevelPanic:
		return "panic"
	case l >= LevelFatal:
		return "fatal"
	case l >= slog.LevelError:
		return "error"
	case l >= slog.LevelWarn:
		return "warning"
	case l >= slog.LevelInfo:
		return "info"
	default:
		return "debug"
	}
}

// hubLogHandler is a slog.Handler that hands each record to the hub log shipper,
// which stores it through the hub. Records are buffered and sent in batches by a
// background goroutine so logging calls never block on the network. Fatal/panic
// records are followed by a synchronous flush (see LogFatal/LogPanic) because the
// process exits or unwinds immediately after the log call.
type hubLogHandler struct {
	// Name the logs are stored under - the provider nickname or a device UDID
	collection string
	level      slog.Level
	attrs      []slog.Attr
}

func newHubLogHandler(collection string, level slog.Level) *hubLogHandler {
	return &hubLogHandler{collection: collection, level: level}
}

func (h *hubLogHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

func (h *hubLogHandler) Handle(_ context.Context, r slog.Record) error {
	providerLog := models.ProviderLog{
		Level:     levelString(r.Level),
		Message:   r.Message,
		Timestamp: r.Time.UnixMilli(),
		Host:      config.ProviderConfig.Nickname,
		EventName: "unknown",
	}
	apply := func(a slog.Attr) {
		if a.Key == "event" {
			providerLog.EventName = a.Value.String()
		}
	}
	for _, a := range h.attrs {
		apply(a)
	}
	r.Attrs(func(a slog.Attr) bool { apply(a); return true })

	hubShipper().enqueue(shippedLog{collection: h.collection, providerLog: &providerLog})
	return nil
}

func (h *hubLogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	out := *h
	out.attrs = append(append([]slog.Attr(nil), h.attrs...), as...)
	return &out
}

func (h *hubLogHandler) WithGroup(name string) slog.Handler {
	return h
}

// multiHandler fans a record out to all handlers. Errors from any handler are
// returned as the first non-nil error; subsequent handlers still run.
type multiHandler []slog.Handler

func (m multiHandler) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range m {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (m multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var firstErr error
	for _, h := range m {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make(multiHandler, len(m))
	for i, h := range m {
		out[i] = h.WithAttrs(attrs)
	}
	return out
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	out := make(multiHandler, len(m))
	for i, h := range m {
		out[i] = h.WithGroup(name)
	}
	return out
}

// ring is a fixed-capacity circular buffer of log entries. When full, pushing
// evicts the oldest entry to make room.
type ring struct {
	mu   sync.Mutex
	data []shippedLog
	head int
	tail int
	size int
	cap  int
}

func newRing(capacity int) *ring {
	return &ring{data: make([]shippedLog, capacity), cap: capacity}
}

// pushFront puts an entry back at the head of the buffer, ahead of everything
// queued since it was popped. It reports false when the buffer is full - newer
// entries filled it in the meantime and the returned entry is the one to lose.
func (r *ring) pushFront(entry shippedLog) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == r.cap {
		return false
	}
	r.head = (r.head - 1 + r.cap) % r.cap
	r.data[r.head] = entry
	r.size++
	return true
}

func (r *ring) push(entry shippedLog) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == r.cap {
		// evict oldest
		r.head = (r.head + 1) % r.cap
		r.size--
	}
	r.data[r.tail] = entry
	r.tail = (r.tail + 1) % r.cap
	r.size++
}

func (r *ring) pop() (shippedLog, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 {
		return shippedLog{}, false
	}
	entry := r.data[r.head]
	// Release the log the slot points to
	r.data[r.head] = shippedLog{}
	r.head = (r.head + 1) % r.cap
	r.size--
	return entry, true
}
