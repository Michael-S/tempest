package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

const (
	// statsReplyDeadline bounds how long the CLI waits for the server after
	// sending the stats request. A snapshot only reads /proc, the Go runtime
	// and the server's state, so it is far quicker than a grain stop.
	statsReplyDeadline = 10 * time.Second
	// statsReplyCap bounds the reply line. Snapshots are well under a KiB,
	// but a generous cap leaves room for later fields.
	statsReplyCap = 4 << 20
)

// statsCommand implements `tempest stats [--format table|json|prometheus]
// [--control-socket PATH]` (M9-01 R5).
func statsCommand(stdout, stderr io.Writer, args []string) int {
	format := "table"
	controlSocket := config.ControlSocket
	fs := flag.NewFlagSet("stats", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&format, "format", "table", "output format: table, json or prometheus")
	fs.StringVar(&controlSocket, "control-socket", controlSocket,
		"the running server's control socket")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest stats [--format table|json|prometheus] [--control-socket PATH]")
		return 2
	}
	switch format {
	case "table", "json", "prometheus":
	default:
		usageError(stderr, fmt.Sprintf("stats: unknown format %q (want table, json or prometheus)", format))
		return 2
	}

	reply, err := readStatsReply(controlSocket)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: stats: %v\n", err)
		return 1
	}
	var snap resourcemon.Snapshot
	if err := json.Unmarshal([]byte(reply), &snap); err != nil {
		fmt.Fprintf(stderr, "tempest: stats: invalid reply: %v\n", err)
		return 1
	}

	switch format {
	case "json":
		buf, err := json.Marshal(snap)
		if err != nil {
			fmt.Fprintf(stderr, "tempest: stats: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(buf))
	case "prometheus":
		fmt.Fprint(stdout, resourcemon.Prometheus(snap))
	default:
		printStatsTable(stdout, snap)
	}
	return 0
}

// readStatsReply sends the stats command over the local control socket and
// returns the single reply line. An "error: ..." reply becomes an error with
// the prefix removed.
func readStatsReply(path string) (string, error) {
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(statsReplyDeadline)); err != nil {
		return "", err
	}
	if _, err := fmt.Fprintf(conn, "stats\n"); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, statsReplyCap)).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "error:") {
		msg := strings.TrimSpace(strings.TrimPrefix(line, "error:"))
		if msg == "" {
			msg = "server refused the request"
		}
		return "", errors.New(msg)
	}
	if line == "" {
		return "", errors.New("empty reply from the server")
	}
	return line, nil
}

// printStatsTable renders the human-readable snapshot. Unavailable sections
// are labelled rather than shown as zeros.
func printStatsTable(w io.Writer, snap resourcemon.Snapshot) {
	fmt.Fprintf(w, "Time: %s\n", snap.Time.Format(time.RFC3339))

	if snap.Process.Available {
		fmt.Fprintln(w, "Server process:")
		fmt.Fprintf(w, "  RSS: %s\n", humanBytes(snap.Process.RSSBytes))
		fmt.Fprintf(w, "  HWM: %s\n", humanBytes(snap.Process.HWMBytes))
		fmt.Fprintf(w, "  VmSize: %s\n", humanBytes(snap.Process.VmSizeBytes))
		if snap.Process.SmapsAvailable {
			fmt.Fprintf(w, "  PSS: %s\n", humanBytes(snap.Process.PssBytes))
			fmt.Fprintf(w, "  Private: %s\n", humanBytes(snap.Process.PrivateBytes))
		} else {
			fmt.Fprintln(w, "  PSS: unavailable (smaps_rollup not readable)")
			fmt.Fprintln(w, "  Private: unavailable (smaps_rollup not readable)")
		}
		fmt.Fprintf(w, "  Threads: %d\n", snap.Process.Threads)
	} else {
		fmt.Fprintln(w, "Server process: unavailable (/proc/self/status not readable)")
	}

	goStats := snap.GoRuntime
	fmt.Fprintln(w, "Go runtime:")
	fmt.Fprintf(w, "  Go heap alloc: %s\n", humanBytes(uintToInt(goStats.HeapAlloc)))
	fmt.Fprintf(w, "  Go heap inuse: %s\n", humanBytes(uintToInt(goStats.HeapInuse)))
	fmt.Fprintf(w, "  Go heap idle: %s\n", humanBytes(uintToInt(goStats.HeapIdle)))
	fmt.Fprintf(w, "  Go heap released: %s\n", humanBytes(uintToInt(goStats.HeapReleased)))
	fmt.Fprintf(w, "  Go stack inuse: %s\n", humanBytes(uintToInt(goStats.StackInuse)))
	fmt.Fprintf(w, "  Go sys: %s\n", humanBytes(uintToInt(goStats.Sys)))
	fmt.Fprintf(w, "  Go next GC: %s\n", humanBytes(uintToInt(goStats.NextGC)))
	fmt.Fprintf(w, "  Go GC cycles: %d\n", goStats.NumGC)
	fmt.Fprintf(w, "  Go goroutines: %d\n", goStats.Goroutines)

	if snap.ServiceCgroup.Available {
		fmt.Fprintf(w, "Service cgroup (%s):\n", snap.ServiceCgroup.Path)
		fmt.Fprintf(w, "  Memory current: %s\n", humanBytes(snap.ServiceCgroup.MemoryCurrentBytes))
		if snap.ServiceCgroup.MemoryUnlimited {
			fmt.Fprintln(w, "  Memory max: unlimited")
		} else {
			fmt.Fprintf(w, "  Memory max: %s\n", humanBytes(snap.ServiceCgroup.MemoryMaxBytes))
		}
	} else {
		fmt.Fprintln(w, "Service cgroup: unavailable (no readable cgroup v2 memory files)")
	}

	fmt.Fprintln(w, "Tempest state:")
	fmt.Fprintf(w, "  Containers running: %d\n", snap.Tempest.ContainersRunning)
	fmt.Fprintf(w, "  Grain sessions cached: %d\n", snap.Tempest.GrainSessionsCached)
	fmt.Fprintf(w, "  Debug rings: %d\n", snap.Tempest.DebugRings)
	fmt.Fprintf(w, "  Debug ring bytes: %s\n", humanBytes(snap.Tempest.DebugRingBytes))

	db := snap.Database
	if db.Available {
		fmt.Fprintln(w, "Database:")
		fmt.Fprintf(w, "  Pool connections: %d open, %d in use, %d idle\n",
			db.PoolOpenConnections, db.PoolInUseConnections, db.PoolIdleConnections)
		fmt.Fprintf(w, "  Pool waits: %d (%s)\n", db.PoolWaitCount, humanSeconds(db.PoolWaitDurationSeconds))
		avgWrite := 0.0
		if db.WriteTxCommitted > 0 {
			avgWrite = db.WriteTxDurationSecondsSum / float64(db.WriteTxCommitted)
		}
		fmt.Fprintf(w, "  Write transactions: %d committed, %d rolled back, avg %s, max %s\n",
			db.WriteTxCommitted, db.WriteTxRolledBack,
			humanSeconds(avgWrite), humanSeconds(db.WriteTxDurationSecondsMax))
		fmt.Fprintf(w, "  Read transactions: %d, total %s\n",
			db.ReadTxCount, humanSeconds(db.ReadTxDurationSecondsSum))
		fmt.Fprintf(w, "  Busy errors: %d\n", db.BusyErrors)
		if db.WALAvailable {
			fmt.Fprintf(w, "  WAL size: %s\n", humanBytes(db.WALBytes))
		} else {
			fmt.Fprintln(w, "  WAL size: unavailable")
		}
	} else {
		fmt.Fprintln(w, "Database: unavailable (no database snapshot)")
	}

	fmt.Fprintln(w, "Interface serving cost (server process):")
	for _, c := range snap.Interfaces.Categories {
		fmt.Fprintf(w, "  %s: %d request(s), %d active, %s in / %s out\n",
			c.Interface, c.Requests, c.Active,
			humanBytes(uintToInt(c.RequestBytes)), humanBytes(uintToInt(c.ResponseBytes)))
	}
	fmt.Fprintf(w, "  capnp websockets open: %d, messages: %d in / %d out, bytes: %s in / %s out\n",
		snap.Interfaces.Capnp.ConnectionsOpen, snap.Interfaces.Capnp.InMessages,
		snap.Interfaces.Capnp.OutMessages,
		humanBytes(uintToInt(snap.Interfaces.Capnp.InBytes)),
		humanBytes(uintToInt(snap.Interfaces.Capnp.OutBytes)))
	for _, g := range snap.Interfaces.Grains {
		fmt.Fprintf(w, "  grain %s: %d request(s), %d active, %s response bytes\n",
			g.GrainID, g.Requests, g.Active, humanBytes(uintToInt(g.ResponseBytes)))
	}
}

func uintToInt(v uint64) int64 {
	if v > uint64(1<<62) {
		return 1 << 62
	}
	return int64(v)
}

// humanSeconds formats a duration in seconds as milliseconds below one second
// and as seconds above it.
func humanSeconds(v float64) string {
	if v < 1 {
		return fmt.Sprintf("%.1f ms", v*1000)
	}
	return fmt.Sprintf("%.3f s", v)
}
