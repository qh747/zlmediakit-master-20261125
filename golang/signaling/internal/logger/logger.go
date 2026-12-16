// Package logger 把信令服务的日志同时写到 stderr 和 log/signaling 下按天轮转的
// 切片文件。切片名、天界与保留策略与 ZLToolKit FileChannel 一致：
// YYYY-MM-DD_NN.log，本地新的一天序号归零，先删超过 MaxDay 的切片，再删
// 最旧的直到剩 FileMaxCount 个。写文件不逐行 fsync，这一点也与其一致——
// FileChannel 的 flush 只在 60 秒节流一次的文件检查里出现。大小在每次写入时
// 检查，是唯一的刻意偏离：测试不用等 60 秒就能转出一个新切片。
//
// Package logger writes the Signaling Service log to stderr and to daily
// slices under log/signaling. Slice names, the day boundary, and retention follow
// ZLToolKit's FileChannel: YYYY-MM-DD_NN.log, reset the index on a new local
// day, drop slices older than MaxDay, then drop the oldest until FileMaxCount
// remains. File writes are not fsynced per line, matching FileChannel, whose
// only flush sits behind its 60 second throttled size check. Size is checked
// on every write, the one deliberate deviation: a test can rotate a slice
// without waiting for the 60 second throttle.
package logger

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Level 与 ZLToolKit 一致：0 Trace、1 Debug、2 Info、3 Warn、4 Error。
// Level matches ZLToolKit: 0 Trace, 1 Debug, 2 Info, 3 Warn, 4 Error.
type Level int

const (
	Trace Level = 0
	Debug Level = 1
	Info  Level = 2
	Warn  Level = 3
	Error Level = 4
)

// Options 挑选文件通道。Now 为零值时用 time.Now。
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

// colorizeLevel 只给行里那个单字母级别套 ANSI 颜色，配色与 ZLToolKit 的
// ConsoleChannel 一致（T 蓝、D 绿、I 青、W 黄、E 红），行内其余部分保持原样。
// 文件切片必须保持无色形式。
// colorizeLevel wraps the single-letter level in the line with ANSI colors
// matching ZLToolKit ConsoleChannel (T blue, D green, I cyan, W yellow, E red).
// The rest of the line stays plain. File slices must keep the uncolored form.
func colorizeLevel(line string) string {
	// 行形如 "2006-01-02 15:04:05.000 L file:line msg\n"，字母紧跟时间戳。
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

// errSink 接收「日志文件出错」的上报句，生产写 os.Stderr；测试换成内存缓冲
// 来断言整句内容，日志行本身不走这个接缝。
// errSink receives the "log file trouble" report lines: production writes to
// os.Stderr, a test swaps in a buffer to assert the sentence. Log lines
// themselves do not go through it.
var errSink io.Writer = os.Stderr

// Init 打开并启用文件通道。它被调用之前日志只落 stderr，单测因此不会建出
// 日志目录。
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

// Close 丢弃文件通道，回到只写 stderr。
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
	// 永远是纯文本：颜色只在写 stderr 时套上。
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
	// writeErrReported 表示本串写失败已报过一次；写成功即复位，下一串失败
	// 会再报，磁盘异常不会从此静默。
	// writeErrReported marks this streak of write failures as already
	// reported; a successful write clears it, so the next streak reports
	// again and disk trouble never goes permanently silent.
	writeErrReported bool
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
	// 行里的时间戳属于调用方。轮转用的是测试注入的同一只时钟，在这里读，
	// 而不是从格式化好的行里解析。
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
			fmt.Fprintf(errSink, "signaling: log file: %v\n", err)
			return
		}
	}
	// 先轮转再追加：启动时重新打开的切片可能已超限，也要轮转。否则本进程的
	// 第一行就会把超限文件继续写大。
	// Rotate before appending, including a slice reopened at startup that is
	// already over the limit. Otherwise the first line of this process grows
	// an oversized file.
	if c.size() > c.maxSize {
		if err := c.changeFile(now); err != nil {
			fmt.Fprintf(errSink, "signaling: log file: %v\n", err)
			return
		}
	}
	if c.f == nil {
		return
	}
	if _, err := c.f.WriteString(line); err != nil {
		// 磁盘坏掉时每行日志的写都会失败，逐行上报会把 stderr 刷成错误
		// 风暴：同一串失败只报第一句，写成功后重新武装。
		// A dead disk fails every line; reporting each one would storm stderr.
		// One report per streak of failures, re-armed by a successful write.
		if !c.writeErrReported {
			c.writeErrReported = true
			fmt.Fprintf(errSink, "signaling: log file: %v\n", err)
		}
	} else {
		c.writeErrReported = false
	}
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

// sliceOrder 先按本地天、再按数字序给切片排序。%02d 命名字典序会把 _100
// 排到 _99 前面，直接按字典删就删错。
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
