// Command ptytest is a throwaway PTY throughput probe for the perf-baseline
// prototype. It spawns a process on a pseudo-terminal and measures how fast
// its output can be drained, the way the terminal drawer will read a PTY.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/creack/pty"
)

func main() {
	bytesN := flag.Int("bytes", 8<<20, "bytes of PTY output to drain")
	reps := flag.Int("reps", 3, "repetitions")
	flag.Parse()

	blocks := (*bytesN + 65535) / 65536
	cmdline := fmt.Sprintf("dd if=/dev/zero bs=65536 count=%d 2>/dev/null", blocks)

	spawnMs := make([]float64, 0, *reps)
	readMBps := make([]float64, 0, *reps)
	var total int64
	for i := 0; i < *reps; i++ {
		start := time.Now()
		cmd := exec.Command("sh", "-c", cmdline)
		ptmx, err := pty.Start(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ptytest: start: %v\n", err)
			os.Exit(1)
		}
		spawnMs = append(spawnMs, float64(time.Since(start).Microseconds())/1000)

		start = time.Now()
		n, err := io.Copy(io.Discard, ptmx)
		elapsed := time.Since(start)
		_ = ptmx.Close()
		_ = cmd.Wait()
		if err != nil {
			fmt.Fprintf(os.Stderr, "ptytest: read: %v\n", err)
			os.Exit(1)
		}
		total = n
		readMBps = append(readMBps, float64(n)/elapsed.Seconds()/1e6)
	}

	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"bytes":    total,
		"spawnMs":  spawnMs,
		"readMBps": readMBps,
	})
}
