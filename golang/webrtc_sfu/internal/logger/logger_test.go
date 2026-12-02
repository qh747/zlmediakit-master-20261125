package logger

import (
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
