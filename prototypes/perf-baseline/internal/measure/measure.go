// Package measure holds the process-sampling helpers of the throwaway
// perf-baseline prototype. It is not production code.
package measure

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RSS returns the resident set size of pid in bytes. macOS and Linux ps
// report RSS in KiB.
func RSS(pid int) (int64, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return 0, fmt.Errorf("process %d is gone", pid)
	}
	kb, err := strconv.ParseInt(strings.Fields(s)[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse rss %q: %w", s, err)
	}
	return kb * 1024, nil
}

// CPUTime returns the CPU time a process has consumed so far.
func CPUTime(pid int) (time.Duration, error) {
	out, err := exec.Command("ps", "-o", "cputime=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return 0, fmt.Errorf("process %d is gone", pid)
	}
	return parseCPUTime(s)
}

// parseCPUTime accepts the formats ps prints: mm:ss, hh:mm:ss and
// dd-hh:mm:ss, with an optional fractional second.
func parseCPUTime(s string) (time.Duration, error) {
	var days time.Duration
	if i := strings.IndexByte(s, '-'); i >= 0 {
		d, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, fmt.Errorf("parse cputime %q: %w", s, err)
		}
		days = time.Duration(d) * 24 * time.Hour
		s = s[i+1:]
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("parse cputime %q", s)
	}
	total := days
	for i, p := range parts {
		f, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0, fmt.Errorf("parse cputime %q: %w", s, err)
		}
		if i == len(parts)-1 {
			total += time.Duration(f * float64(time.Second))
		} else {
			total += time.Duration(f) * time.Minute
			if len(parts) == 3 && i == 0 {
				total -= time.Duration(f) * time.Minute
				total += time.Duration(f) * time.Hour
			}
		}
	}
	return total, nil
}

// SampleRSSMB takes n samples of pid's RSS, interval apart, and returns the
// median in MiB.
func SampleRSSMB(pid int, n int, interval time.Duration) (float64, error) {
	samples := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		if i > 0 {
			time.Sleep(interval)
		}
		b, err := RSS(pid)
		if err != nil {
			return 0, err
		}
		samples = append(samples, float64(b)/(1<<20))
	}
	return Median(samples), nil
}

// CPUPercent measures how much of one core pid consumed over window,
// expressed as a percentage (100 = one full core).
func CPUPercent(pid int, window time.Duration) (float64, error) {
	t0, err := CPUTime(pid)
	if err != nil {
		return 0, err
	}
	start := time.Now()
	time.Sleep(window)
	t1, err := CPUTime(pid)
	if err != nil {
		return 0, err
	}
	wall := time.Since(start)
	if wall <= 0 {
		return 0, fmt.Errorf("zero wall time")
	}
	return float64(t1-t0) / float64(wall) * 100, nil
}

// Median returns the median of xs; it returns 0 for an empty slice.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := append([]float64(nil), xs...)
	sort.Float64s(cp)
	m := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[m]
	}
	return (cp[m-1] + cp[m]) / 2
}

// MinMax returns the smallest and largest value.
func MinMax(xs []float64) (float64, float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	lo, hi := xs[0], xs[0]
	for _, x := range xs[1:] {
		if x < lo {
			lo = x
		}
		if x > hi {
			hi = x
		}
	}
	return lo, hi
}

// MachineInfo describes the machine and toolchain the numbers came from.
func MachineInfo() map[string]string {
	info := map[string]string{
		"goos":     runtime.GOOS,
		"goarch":   runtime.GOARCH,
		"goversion": runtime.Version(),
		"cpus":     strconv.Itoa(runtime.NumCPU()),
	}
	cmds := map[string][]string{
		"os_version": {"sw_vers", "-productVersion"},
		"cpu":        {"sysctl", "-n", "machdep.cpu.brand_string"},
		"mem_bytes":  {"sysctl", "-n", "hw.memsize"},
		"uname":      {"uname", "-sr"},
	}
	for k, args := range cmds {
		if out, err := exec.Command(args[0], args[1:]...).Output(); err == nil {
			info[k] = strings.TrimSpace(string(out))
		}
	}
	return info
}

// WaitForFile waits until path exists, returning how long it took.
func WaitForFile(path string, timeout time.Duration) (time.Duration, error) {
	start := time.Now()
	for time.Since(start) < timeout {
		if _, err := os.Stat(path); err == nil {
			return time.Since(start), nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Since(start), fmt.Errorf("timed out waiting for %s", path)
}
