package bootstrap

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

func TestSwitchableWriterBuffersUntilSettled(t *testing.T) {
	w := &switchableWriter{buf: &bytes.Buffer{}}
	if _, err := w.Write([]byte("startup")); err != nil {
		t.Fatal(err)
	}

	var dst bytes.Buffer
	w.settle(&dst, true)
	if got := dst.String(); got != "startup" {
		t.Fatalf("buffered output was not flushed, got %q", got)
	}

	if _, err := w.Write([]byte(" running")); err != nil {
		t.Fatal(err)
	}
	if got := dst.String(); got != "startup running" {
		t.Fatalf("output did not follow the settled writer, got %q", got)
	}
}

func TestSwitchableWriterDiscardsBufferedOutput(t *testing.T) {
	w := &switchableWriter{buf: &bytes.Buffer{}}
	_, _ = w.Write([]byte("startup"))

	w.settle(io.Discard, false)
	if _, err := w.Write([]byte(" later")); err != nil {
		t.Fatal(err)
	}
	if w.buf != nil {
		t.Fatal("buffer should be dropped after settle")
	}
	if w.w != io.Discard {
		t.Fatalf("writer should discard output, got %T", w.w)
	}
}

func TestLogEnabledInSetting(t *testing.T) {
	set := func(value string) {
		op.Cache.SetSetting(conf.LogEnabled, &model.SettingItem{Key: conf.LogEnabled, Value: value})
	}
	t.Cleanup(func() { set("true") })

	set("false")
	if logEnabledInSetting() {
		t.Fatal("false setting must disable logging")
	}
	set("true")
	if !logEnabledInSetting() {
		t.Fatal("true setting must enable logging")
	}
	set("1")
	if !logEnabledInSetting() {
		t.Fatal("1 setting must enable logging")
	}
}

func TestApplyLogSettingControlsLogFile(t *testing.T) {
	oldConf := conf.Conf
	oldWriter := logWriter
	t.Cleanup(func() {
		logLock.Lock()
		closeLogFile()
		logWriter = oldWriter
		logLock.Unlock()
		conf.Conf = oldConf
		op.Cache.SetSetting(conf.LogEnabled, &model.SettingItem{Key: conf.LogEnabled, Value: "true"})
	})

	conf.Conf = conf.DefaultConfig(t.TempDir())
	logWriter = &switchableWriter{buf: &bytes.Buffer{}}

	op.Cache.SetSetting(conf.LogEnabled, &model.SettingItem{Key: conf.LogEnabled, Value: "false"})
	_, _ = logWriter.Write([]byte("startup line"))
	ApplyLogSetting()
	_, _ = logWriter.Write([]byte("later line"))
	if _, err := os.Stat(conf.Conf.Log.Name); !os.IsNotExist(err) {
		t.Fatalf("log file must not be created while logging is disabled, stat err: %v", err)
	}

	op.Cache.SetSetting(conf.LogEnabled, &model.SettingItem{Key: conf.LogEnabled, Value: "true"})
	ApplyLogSetting()
	_, _ = logWriter.Write([]byte("enabled line"))
	if _, err := os.Stat(conf.Conf.Log.Name); err != nil {
		t.Fatalf("log file should be created after enabling logging: %v", err)
	}

	op.Cache.SetSetting(conf.LogEnabled, &model.SettingItem{Key: conf.LogEnabled, Value: "false"})
	ApplyLogSetting()
	if _, err := os.Stat(conf.Conf.Log.Name); !os.IsNotExist(err) {
		t.Fatalf("existing log file should be deleted on disable, stat err: %v", err)
	}
}

func TestRemoveLogFilesOnlyRemovesOwnRotations(t *testing.T) {
	oldConf := conf.Conf
	t.Cleanup(func() { conf.Conf = oldConf })

	dir := t.TempDir()
	conf.Conf = &conf.Config{Log: conf.LogConfig{Name: filepath.Join(dir, "log.log")}}
	create := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	active := create("log.log")
	rotated := create("log-2024-01-02T03-04-05.000.log")
	compressed := create("log-2024-01-02T03-04-05.000.log.gz")
	unrelated := create("log-notes.log")

	removeLogFiles()

	for _, p := range []string{active, rotated, compressed} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should have been removed, stat err: %v", filepath.Base(p), err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated file must be kept: %v", err)
	}
}
