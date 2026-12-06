// Package logger writes the Signaling Service log to stderr and to daily
// slices under log/sfu. Slice names, the day boundary, and retention follow
// ZLToolKit's FileChannel: YYYY-MM-DD_NN.log, reset the index on a new local
// day, drop slices older than MaxDay, then drop the oldest until FileMaxCount
// remains. Size is checked on every write so a test can rotate a slice
// without waiting for ZLToolKit's 60 second throttle.
package logger

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Level matches ZLToolKit: 0 Trace, 1 Debug, 2 Info, 3 Warn, 4 Error.
type Level int

const (
	Trace Level = 0
	Debug Level = 1
	Info  Level = 2
	Warn  Level = 3
	Error Level = 4
)

// Options selects the file channel. A zero Now uses time.Now.
type Options struct {
	Level         Level
	Dir           string
	MaxDay        int
	FileMaxCount  int
	FileMaxSizeMB int
	Now           func() time.Time
}

type lineWriter interface {
	write(line string)
}

type stderrWriter struct{}

func (stderrWriter) write(line string) {
	os.Stderr.WriteString(colorizeLevel(line))
}

// colorizeLevel wraps the single-letter level in the line with ANSI colors
// matching ZLToolKit ConsoleChannel (T blue, D green, I cyan, W yellow, E red).
// The rest of the line stays plain. File slices must keep the uncolored form.
func colorizeLevel(line string) string {
	// "2006-01-02 15:04:05.000 L file:line msg\n" — letter is after the timestamp.
	const tsLen = len("2006-01-02 15:04:05.000")
	if len(line) < tsLen+2 || line[tsLen] != ' ' {
		return line
	}
	letter := line[tsLen+1]
	var open string
	switch letter {
	case 'T':
		open = "\033[34m"
	case 'D':
		open = "\033[32m"
	case 'I':
		open = "\033[36m"
	case 'W':
		open = "\033[33m"
	case 'E':
		open = "\033[31m"
	default:
		return line
	}
	return line[:tsLen+1] + open + string(letter) + "\033[0m" + line[tsLen+2:]
}

var (
	mu       sync.Mutex
	minLevel            = Debug
	sink     lineWriter = stderrWriter{}
	clock               = time.Now
)

// Init switches on the file channel. Until it is called, lines go to stderr
// only, so unit tests do not create a log directory.
func Init(opt Options) error {
	ch, err := openChannel(opt)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if prev, ok := sink.(*channel); ok {
		prev.close()
	}
	minLevel = opt.Level
	sink = ch
	clock = time.Now
	if opt.Now != nil {
		clock = opt.Now
	}
	return nil
}

// Close drops the file channel and returns to stderr.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if prev, ok := sink.(*channel); ok {
		prev.close()
	}
	sink = stderrWriter{}
	minLevel = Debug
	clock = time.Now
}

func Tracef(format string, args ...any) { logf(Trace, format, args...) }
func Debugf(format string, args ...any) { logf(Debug, format, args...) }
func Infof(format string, args ...any)  { logf(Info, format, args...) }
func Warnf(format string, args ...any)  { logf(Warn, format, args...) }
func Errorf(format string, args ...any) { logf(Error, format, args...) }

func logf(level Level, format string, args ...any) {
	_, file, line, ok := runtime.Caller(2)
	if !ok {
		file = "?"
		line = 0
	}
	msg := fmt.Sprintf(format, args...)
	mu.Lock()
	defer mu.Unlock()
	if level < minLevel {
		return
	}
	sink.write(formatLine(clock(), level, filepath.Base(file), line, msg))
}

func formatLine(now time.Time, level Level, file string, line int, msg string) string {
	letter := [...]string{"T", "D", "I", "W", "E"}[level]
	// Always plain text: color is applied only when writing to stderr.
	return fmt.Sprintf("%s %s %s:%d %s\n", now.Format("2006-01-02 15:04:05.000"), letter, file, line, msg)
}

type channel struct {
	dir      string
	maxDay   int
	maxCount int
	maxSize  int64
	now      func() time.Time
	files    []string
	index    int
	lastDay  int
	path     string
	f        *os.File
}

func openChannel(opt Options) (*channel, error) {
	if opt.Dir == "" {
		return nil, fmt.Errorf("log dir is empty")
	}
	if err := os.MkdirAll(opt.Dir, 0o755); err != nil {
		return nil, err
	}
	maxDay := opt.MaxDay
	if maxDay < 1 {
		maxDay = 1
	}
	maxCount := opt.FileMaxCount
	if maxCount < 1 {
		maxCount = 1
	}
	maxSize := opt.FileMaxSizeMB
	if maxSize < 1 {
		maxSize = 1
	}
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	ch := &channel{
		dir:      opt.Dir,
		maxDay:   maxDay,
		maxCount: maxCount,
		maxSize:  int64(maxSize) * 1024 * 1024,
		now:      now,
		lastDay:  -1,
	}
	entries, err := os.ReadDir(opt.Dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		ch.files = append(ch.files, filepath.Join(opt.Dir, e.Name()))
	}
	sort.Strings(ch.files)
	prefix := now().Format("2006-01-02") + "_"
	for _, p := range ch.files {
		name := filepath.Base(p)
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".log") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".log"))
		if err != nil {
			continue
		}
		if n >= ch.index {
			ch.index = n
		}
	}
	return ch, nil
}

func (c *channel) write(line string) {
	// The timestamp in the line is the caller's. Rotation uses the same clock
	// the tests inject, which is read here rather than from the formatted line.
	now := c.now()
	os.Stderr.WriteString(colorizeLevel(line))
	day := localDay(now)
	if day != c.lastDay {
		if c.lastDay != -1 {
			c.index = 0
		}
		c.lastDay = day
		if err := c.changeFile(now); err != nil {
			fmt.Fprintf(os.Stderr, "webrtc_sfu: log file: %v\n", err)
			return
		}
	}
	// Rotate before appending, including a slice reopened at startup that is
	// already over the limit. Otherwise the first line of this process grows
	// an oversized file.
	if c.size() > c.maxSize {
		if err := c.changeFile(now); err != nil {
			fmt.Fprintf(os.Stderr, "webrtc_sfu: log file: %v\n", err)
			return
		}
	}
	if c.f == nil {
		return
	}
	c.f.WriteString(line)
	c.f.Sync()
}

func (c *channel) changeFile(now time.Time) error {
	if c.f != nil {
		c.f.Close()
		c.f = nil
	}
	name := fmt.Sprintf("%s_%02d.log", now.Format("2006-01-02"), c.index)
	c.index++
	c.path = filepath.Join(c.dir, name)
	f, err := os.OpenFile(c.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	c.f = f
	if !contains(c.files, c.path) {
		c.files = append(c.files, c.path)
	}
	c.clean(now)
	return nil
}

func (c *channel) clean(now time.Time) {
	today := localDay(now)
	sort.Slice(c.files, func(i, j int) bool {
		di, ii := sliceOrder(c.files[i])
		dj, ij := sliceOrder(c.files[j])
		if di != dj {
			return di < dj
		}
		return ii < ij
	})
	kept := make([]string, 0, len(c.files))
	for _, p := range c.files {
		if p != c.path && today >= fileDay(p)+c.maxDay {
			os.Remove(p)
			continue
		}
		kept = append(kept, p)
	}
	c.files = kept
	for len(c.files) > c.maxCount {
		oldest := c.files[0]
		if oldest == c.path {
			break
		}
		os.Remove(oldest)
		c.files = c.files[1:]
	}
}

func (c *channel) size() int64 {
	if c.f == nil {
		return 0
	}
	fi, err := c.f.Stat()
	if err != nil {
		return 0
	}
	return fi.Size()
}

func (c *channel) close() {
	if c.f != nil {
		c.f.Close()
		c.f = nil
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func localDay(t time.Time) int {
	t = t.In(time.Local)
	y, m, d := t.Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, time.Local)
	return int(noon.Unix() / 86400)
}

// sliceOrder orders slices by local day and then numeric index. A lexical
// sort of the %02d names deletes _100 before _99.
func sliceOrder(path string) (day, index int) {
	day = fileDay(path)
	base := strings.TrimSuffix(filepath.Base(path), ".log")
	if i := strings.LastIndex(base, "_"); i >= 0 {
		n, err := strconv.Atoi(base[i+1:])
		if err == nil {
			index = n
		}
	}
	return day, index
}

func fileDay(path string) int {
	name := filepath.Base(path)
	if len(name) < len("2006-01-02") {
		return 0
	}
	t, err := time.ParseInLocation("2006-01-02", name[:len("2006-01-02")], time.Local)
	if err != nil {
		return 0
	}
	return localDay(t)
}
