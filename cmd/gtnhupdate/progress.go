package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// bar draws a single-line progress bar on stderr:
//
//	⇣ Скачивание 2.9.2  ██████████████░░░░░░░░░░  58%  412/748 МБ  23.4 МБ/с  ~0:14
//
// It redraws at most every 100 ms and finishes with a summary line.
type bar struct {
	mu      sync.Mutex
	label   string
	total   int64
	done    int64
	bytes   bool // show sizes and speed (otherwise counts)
	start   time.Time
	last    time.Time
	lastLen int
	note    string
}

const barWidth = 28

func newBar(label string, total int64, bytes bool) *bar {
	b := &bar{label: label, total: total, bytes: bytes, start: time.Now()}
	b.draw(true)
	return b
}

func (b *bar) Add(n int64) {
	b.mu.Lock()
	b.done += n
	b.draw(false)
	b.mu.Unlock()
}

func (b *bar) AddTotal(n int64) {
	b.mu.Lock()
	b.total += n
	b.mu.Unlock()
}

func (b *bar) Set(n int64) {
	b.mu.Lock()
	b.done = n
	b.draw(false)
	b.mu.Unlock()
}

// Note shows a short text after the bar (the current file, say).
func (b *bar) Note(s string) {
	b.mu.Lock()
	b.note = s
	b.draw(false)
	b.mu.Unlock()
}

func (b *bar) Write(p []byte) (int, error) {
	b.Add(int64(len(p)))
	return len(p), nil
}

func (b *bar) Done() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.total > 0 {
		b.done = b.total
	}
	b.note = ""
	b.render()
	el := time.Since(b.start)
	fmt.Fprintf(os.Stderr, "  %s\n", dim(fmtDuration(el)))
	b.lastLen = 0
}

func (b *bar) draw(force bool) {
	now := time.Now()
	if !force && now.Sub(b.last) < 100*time.Millisecond {
		return
	}
	b.last = now
	b.render()
}

func (b *bar) render() {
	frac := 0.0
	if b.total > 0 {
		frac = float64(b.done) / float64(b.total)
		if frac > 1 {
			frac = 1
		}
	}
	full := int(frac * barWidth)
	var sb strings.Builder
	sb.WriteString("\r  ")
	sb.WriteString(padRight(b.label, 22))
	sb.WriteString(" ")
	sb.WriteString(green(strings.Repeat("█", full)))
	if full < barWidth {
		// A partial block makes slow progress visible.
		parts := []rune("░▏▎▍▌▋▊▉")
		if i := int((frac*barWidth - float64(full)) * 8); i > 0 {
			sb.WriteString(green(string(parts[i])))
		} else {
			sb.WriteString(dim(string(parts[0])))
		}
		sb.WriteString(dim(strings.Repeat("░", barWidth-full-1)))
	}
	fmt.Fprintf(&sb, " %3.0f%%", frac*100)
	el := time.Since(b.start).Seconds()
	if b.bytes {
		fmt.Fprintf(&sb, "  %s/%s", fmtSize(b.done), fmtSize(b.total))
		if el > 0.5 {
			speed := float64(b.done) / el
			fmt.Fprintf(&sb, "  %s/с", fmtSize(int64(speed)))
		}
	} else {
		fmt.Fprintf(&sb, "  %d/%d", b.done, b.total)
	}
	if el > 1 && b.done > 0 && b.done < b.total {
		left := time.Duration(el/frac*(1-frac)) * time.Second
		fmt.Fprintf(&sb, "  ~%s", fmtDuration(left))
	}
	if b.note != "" {
		sb.WriteString("  " + dim(truncate(b.note, 40)))
	}
	line := sb.String()
	n := visibleLen(line)
	if n < b.lastLen {
		line += strings.Repeat(" ", b.lastLen-n)
	}
	b.lastLen = n
	io.WriteString(os.Stderr, line)
}

// spinner is for steps of unknown length.
type spinner struct {
	stop chan struct{}
	wg   sync.WaitGroup
}

func spin(label string) *spinner {
	s := &spinner{stop: make(chan struct{})}
	s.wg.Go(func() {
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(os.Stderr, "\r  %s %s", cyan(string(frames[i%len(frames)])), label)
			select {
			case <-s.stop:
				fmt.Fprintf(os.Stderr, "\r  %s %s\n", green("✓"), label)
				return
			case <-t.C:
			}
		}
	})
	return s
}

func (s *spinner) Done() {
	close(s.stop)
	s.wg.Wait()
}

func fmtSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f ГБ", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f МБ", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f КБ", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d Б", n)
}

func fmtDuration(d time.Duration) string {
	s := int(d.Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return "…" + string(r[len(r)-n+1:])
}

func padRight(s string, n int) string {
	if k := utf8.RuneCountInString(s); k < n {
		return s + strings.Repeat(" ", n-k)
	}
	return s
}

// visibleLen counts runes, skipping ANSI escape sequences.
func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case r == '\x1b':
			esc = true
		case esc:
			if r == 'm' {
				esc = false
			}
		case r != '\r':
			n++
		}
	}
	return n
}

var useColor = os.Getenv("NO_COLOR") == ""

func paint(code, s string) string {
	if !useColor || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func green(s string) string  { return paint("32", s) }
func yellow(s string) string { return paint("33", s) }
func red(s string) string    { return paint("31", s) }
func cyan(s string) string   { return paint("36", s) }
func bold(s string) string   { return paint("1", s) }
func dim(s string) string    { return paint("2", s) }
