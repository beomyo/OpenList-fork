package bootstrap

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/OpenListTeam/OpenList/v4/cmd/flags"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/logbuf"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/natefinch/lumberjack"
	"github.com/sirupsen/logrus"
)

func init() {
	formatter := logrus.TextFormatter{
		ForceColors:               true,
		EnvironmentOverrideColors: true,
		TimestampFormat:           "2006-01-02 15:04:05",
		FullTimestamp:             true,
	}
	logrus.SetFormatter(&formatter)
	utils.Log.SetFormatter(&formatter)
	logrus.AddHook(fatalLogHook{})
	logrus.AddHook(ringBufferHook{})
	// logrus.SetLevel(logrus.DebugLevel)
}

// ringBufferHook mirrors recent logrus entries into an in-memory ring so the
// admin UI can show live logs even when no log file exists. It is safe to keep
// installed while logging is disabled: the buffer is cleared on disable and
// nothing is written to disk.
type ringBufferHook struct{}

func (ringBufferHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

func (ringBufferHook) Fire(entry *logrus.Entry) error {
	if logDisabled.Load() {
		return nil
	}
	// 只存原始消息：entry.String() 带 ANSI 颜色和重复的时间/级别前缀，
	// 前端自己会补时间与级别，存原文更干净也更好按关键字搜索。
	logbuf.Append(entry.Level.String(), strings.TrimSpace(entry.Message))
	return nil
}

// fatalLogHook makes fatal/panic messages visible on stderr even when all
// regular logging is disabled or still buffered, so a startup failure never
// becomes a silent exit.
type fatalLogHook struct{}

func (fatalLogHook) Levels() []logrus.Level {
	return []logrus.Level{logrus.FatalLevel, logrus.PanicLevel}
}

func (fatalLogHook) Fire(entry *logrus.Entry) error {
	if !logWriter.buffering() && !logDisabled.Load() {
		return nil
	}
	logWriter.flushTo(os.Stderr)
	if line, err := entry.String(); err == nil {
		_, _ = io.WriteString(os.Stderr, line)
	}
	return nil
}

func setLog(l *logrus.Logger) {
	if flags.Debug || flags.Dev {
		l.SetLevel(logrus.DebugLevel)
		l.SetReportCaller(true)
	} else {
		l.SetLevel(logrus.InfoLevel)
		l.SetReportCaller(false)
	}
}

// switchableWriter is the single sink of every logger (logrus, gin, gorm, the
// standard library logger). Its destination can be swapped at runtime, which
// lets the web setting turn logging on or off without restarting the server.
//
// Before the persisted settings are loaded, writes are buffered in memory. The
// buffer is either flushed into the real destination or thrown away once the
// log_enabled setting is known, so a disabled log setting never creates a log
// file (not even the lines emitted during startup).
type switchableWriter struct {
	mu  sync.Mutex
	w   io.Writer
	buf *bytes.Buffer
}

func (w *switchableWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf != nil {
		return w.buf.Write(p)
	}
	if w.w == nil {
		return len(p), nil
	}
	return w.w.Write(p)
}

// settle stops buffering and points the writer at next. When flush is true the
// buffered startup output is written to next first. A nil next discards all
// further output.
func (w *switchableWriter) settle(next io.Writer, flush bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if flush && next != nil && w.buf != nil && w.buf.Len() > 0 {
		_, _ = next.Write(w.buf.Bytes())
	}
	w.buf = nil
	w.w = next
}

func (w *switchableWriter) buffering() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf != nil
}

func (w *switchableWriter) flushTo(dst io.Writer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf != nil && w.buf.Len() > 0 {
		_, _ = dst.Write(w.buf.Bytes())
		w.buf.Reset()
	}
}

var (
	logWriter   = &switchableWriter{buf: &bytes.Buffer{}}
	logLock     sync.Mutex
	logFile     *lumberjack.Logger
	logDisabled atomic.Bool
)

func Log() {
	setLog(logrus.StandardLogger())
	setLog(utils.Log)
	// Route everything through logWriter while the persisted settings are not
	// loaded yet; the startup output is buffered in memory.
	logrus.SetOutput(logWriter)
	utils.Log.SetOutput(logWriter)
	log.SetOutput(logWriter)
	utils.Log.Infof("init logrus...")
	utils.Log = logrus.StandardLogger()
}

// InitLogOutput applies the log_enabled setting from the database and keeps it
// applied when an administrator changes it in the web UI.
func InitLogOutput() {
	op.RegisterSettingChangingCallback(ApplyLogSetting)
	ApplyLogSetting()
}

func logEnabledInSetting() bool {
	// Missing setting (e.g. very old database) keeps the historical behaviour.
	v := setting.GetStr(conf.LogEnabled, "true")
	return v == "true" || v == "1"
}

// ApplyLogSetting switches the log output according to the web setting.
func ApplyLogSetting() {
	logLock.Lock()
	defer logLock.Unlock()

	if !logEnabledInSetting() {
		// Make sure nothing is written anywhere and remove what previous runs
		// may have left behind.
		logDisabled.Store(true)
		logWriter.settle(io.Discard, false)
		closeLogFile()
		removeLogFiles()
		cleanupDaemonStartLog()
		// Drop the in-memory ring too: "no traces left behind" also means no
		// leftover log lines kept in process memory.
		logbuf.Reset()
		return
	}

	logDisabled.Store(false)
	if !conf.Conf.Log.Enable {
		// The log file is disabled in config.json; keep the historical
		// behaviour of logging to the console only.
		logWriter.settle(os.Stderr, true)
		closeLogFile()
		return
	}

	if logFile == nil {
		logConfig := conf.Conf.Log
		logFile = &lumberjack.Logger{
			Filename:   logConfig.Name,
			MaxSize:    logConfig.MaxSize, // megabytes
			MaxBackups: logConfig.MaxBackups,
			MaxAge:     logConfig.MaxAge,   //days
			Compress:   logConfig.Compress, // disabled by default
		}
	}
	var w io.Writer = logFile
	if flags.Debug || flags.Dev || flags.LogStd {
		w = io.MultiWriter(os.Stdout, logFile)
	}
	logWriter.settle(w, true)
}

func closeLogFile() {
	if logFile != nil {
		_ = logFile.Close()
		logFile = nil
	}
}

// removeLogFiles deletes the configured log file, its lumberjack rotations and
// the log directory when it is empty afterwards.
func removeLogFiles() {
	name := conf.Conf.Log.Name
	if name == "" {
		return
	}
	_ = os.Remove(name)

	dir := filepath.Dir(name)
	base := filepath.Base(name)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if ext != "" {
		// Rotated files are named <stem>-2006-01-02T15-04-05.000<ext>[.gz];
		// match that shape exactly so other files are never touched.
		pattern := regexp.MustCompile(`^` + regexp.QuoteMeta(stem) +
			`-\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}\.\d{3}` +
			regexp.QuoteMeta(ext) + `(?:\.gz)?$`)
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				n := entry.Name()
				if n == base {
					continue
				}
				if pattern.MatchString(n) {
					_ = os.Remove(filepath.Join(dir, n))
				}
			}
		}
	}
	// Only removes the directory if nothing else lives there.
	_ = os.Remove(dir)
}

// cleanupDaemonStartLog removes the file `openlist start` redirects the child
// process output into. It is only touched when the process was really started
// as a daemon and logging is disabled.
func cleanupDaemonStartLog() {
	if os.Getenv("OPENLIST_DAEMON") != "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	_ = os.Remove(filepath.Join(filepath.Dir(exe), "daemon", "start.log"))
}

// logStdoutf prints to stdout only while logging is enabled, so that console
// output does not end up in a redirected file either.
func logStdoutf(format string, args ...any) {
	if logEnabledInSetting() {
		fmt.Printf(format, args...)
	}
}

// LogEnabled reports whether log output is currently enabled (used by call
// sites that print directly to stdout, e.g. the initial admin password).
func LogEnabled() bool { return !logDisabled.Load() }
