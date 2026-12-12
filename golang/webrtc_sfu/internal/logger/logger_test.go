package logger

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFileSliceRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 15, 4, 5, 123000000, time.Local)
	old := filepath.Join(dir, "2000-01-01_00.log")
	if err := os.WriteFile(old, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 都在留存窗口内，只有切片数量上限会删它们。
	// Inside the retention window, so only the slice count removes them.
	for _, name := range []string{"2026-12-01_00.log", "2026-12-02_00.log", "2026-12-02_01.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("keep-candidate\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        7,
		FileMaxCount:  2,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)

	Infof("hello-marker")
	Debugf("hidden-marker")

	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("file older than max_day still present: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 2 {
		t.Fatalf("log files = %v, want 2 after the slice cap", matches)
	}
	body, err := os.ReadFile(filepath.Join(dir, "2026-12-03_00.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "2026-12-03 15:04:05.123 I ") || !strings.Contains(text, "logger_test.go:") || !strings.Contains(text, "hello-marker") {
		t.Errorf("line = %q, want time, level, file:line, message", text)
	}
	if strings.Contains(text, "hidden-marker") {
		t.Errorf("debug line written at info level: %q", text)
	}
	if strings.Contains(text, "\033[") {
		t.Errorf("file slice must stay plain text, got ANSI in %q", text)
	}
}

func TestColorizeLevelWrapsLetterOnly(t *testing.T) {
	plain := "2026-12-03 15:04:05.123 I logger.go:1 hello\n"
	got := colorizeLevel(plain)
	want := "2026-12-03 15:04:05.123 \033[36mI\033[0m logger.go:1 hello\n"
	if got != want {
		t.Fatalf("colorizeLevel = %q, want %q", got, want)
	}
	if colorizeLevel("short") != "short" {
		t.Fatal("short line should pass through")
	}
	for _, c := range []struct {
		letter byte
		code   string
	}{
		{'T', "\033[34m"},
		{'D', "\033[32m"},
		{'W', "\033[33m"},
		{'E', "\033[31m"},
	} {
		line := "2026-12-03 15:04:05.123 " + string(c.letter) + " x\n"
		out := colorizeLevel(line)
		if !strings.Contains(out, c.code+string(c.letter)+"\033[0m") {
			t.Errorf("letter %c: got %q", c.letter, out)
		}
	}
}

func TestOversizedSliceRotatesBeforeAppend(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 8, 0, 0, 0, time.Local)
	if err := os.WriteFile(filepath.Join(dir, "2026-12-03_00.log"), []byte(strings.Repeat("x", 1024*1024+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        7,
		FileMaxCount:  10,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)
	Infof("fresh-slice")
	old, err := os.ReadFile(filepath.Join(dir, "2026-12-03_00.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(old), "fresh-slice") {
		t.Fatal("appended to a slice that was already over the size limit")
	}
	body, err := os.ReadFile(filepath.Join(dir, "2026-12-03_01.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "fresh-slice") {
		t.Fatalf("new slice = %q, want the line that did not fit", body)
	}
}

func TestSliceCapDeletesOldestByIndex(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.Local)
	for _, name := range []string{"2026-12-03_99.log", "2026-12-03_100.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("slice\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        30,
		FileMaxCount:  2,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)
	Infof("today")
	if _, err := os.Stat(filepath.Join(dir, "2026-12-03_99.log")); !os.IsNotExist(err) {
		t.Fatalf("older slice _99 still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-12-03_100.log")); err != nil {
		t.Fatalf("newer slice _100 was deleted: %v", err)
	}
}

func TestFileRotatesOnSizeAndDay(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 3, 1, 0, 0, 0, time.Local)
	cur := day
	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        7,
		FileMaxCount:  10,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return cur },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)

	Infof("%s", strings.Repeat("x", 1024*1024))
	Infof("next-slice")
	if _, err := os.Stat(filepath.Join(dir, "2026-12-03_01.log")); err != nil {
		t.Fatalf("size rotation did not open the next slice: %v", err)
	}

	cur = day.Add(48 * time.Hour)
	Infof("new-day")
	body, err := os.ReadFile(filepath.Join(dir, "2026-12-05_00.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "new-day") {
		t.Errorf("new day did not reset the slice index, body %q", body)
	}
}

// killSlice 关掉当前正被写入的切片文件句柄，此后每次写文件都像磁盘坏掉
// 一样失败。
// killSlice closes the slice file currently being written, so every following
// file write fails the way a dead disk does.
func killSlice(t *testing.T) {
	t.Helper()
	mu.Lock()
	ch, ok := sink.(*channel)
	if !ok {
		mu.Unlock()
		t.Fatal("file channel is not active")
	}
	f := ch.f
	mu.Unlock()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// 写文件失败必须在 stderr 上报，同一串失败只报第一句，磁盘坏掉不会把 stderr
// 刷成错误风暴。
// A file write failure must surface on stderr, and one streak of failures
// reports only its first line, so a dead disk does not storm stderr.
func TestFileWriteFailureReportedOncePerStreak(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 1, 0, 0, 0, time.Local)
	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        7,
		FileMaxCount:  10,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)

	var report bytes.Buffer
	prev := errSink
	errSink = &report
	t.Cleanup(func() { errSink = prev })

	Infof("before-failure")
	killSlice(t)

	Infof("fails-a")
	Infof("fails-b")

	out := report.String()
	if n := strings.Count(out, "webrtc_sfu: log file:"); n != 1 {
		t.Fatalf("write-failure reports = %d, want exactly one per streak, stderr: %q", n, out)
	}
	if !strings.Contains(out, "file already closed") {
		t.Errorf("report should carry the underlying write error, got %q", out)
	}
}

// 写成功后去重重新武装：下一串失败再报一句，磁盘异常不会从此静默。
// A successful write re-arms the dedup: the next streak of failures reports
// again, so disk trouble never goes permanently silent.
func TestFileWriteFailureRearmsAfterSuccess(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 3, 1, 0, 0, 0, time.Local)
	cur := now
	err := Init(Options{
		Level:         Info,
		Dir:           dir,
		MaxDay:        7,
		FileMaxCount:  10,
		FileMaxSizeMB: 1,
		Now:           func() time.Time { return cur },
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)

	var report bytes.Buffer
	prev := errSink
	errSink = &report
	t.Cleanup(func() { errSink = prev })

	Infof("before-failure")
	killSlice(t)
	Infof("fails-a")

	// 跨天轮转开出一个能写的新切片，一次成功写把去重武装回来。
	// A day rollover opens a writable slice; one successful write re-arms.
	cur = now.Add(24 * time.Hour)
	Infof("recovered")
	killSlice(t)
	Infof("fails-b")

	out := report.String()
	if n := strings.Count(out, "webrtc_sfu: log file:"); n != 2 {
		t.Fatalf("write-failure reports = %d, want one per streak of failures, stderr: %q", n, out)
	}
}
