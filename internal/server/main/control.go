package servermain

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/internal/common/types"
)

// The local control socket (M5-04).
//
// `tempest backup` runs in a separate process, but only the server can stop a
// grain's container: the containers and their launcher children belong to this
// process. Without a way to ask the server to stop a grain, a backup taken
// while the service runs would copy a half-written sandbox. The socket is that
// way: one line request, one line reply, same uid or root only.
//
// The protocol is deliberately tiny and versionless. A command this server does
// not know is answered with an error line, so a newer CLI degrades to copying
// live data with a warning instead of failing the whole backup.

const (
	// controlRequestTimeout bounds how long a client may take to send its
	// request, not how long a stop takes: after a request is read the reply
	// is written with controlReplyTimeout.
	controlRequestTimeout = 30 * time.Second
	// controlReplyTimeout bounds a command that stops a container. Killing a
	// container cancels its context, so this is a generous ceiling rather
	// than an expected wait.
	controlReplyTimeout = 2 * time.Minute
	// controlMaxLine bounds one request line.
	controlMaxLine = 4096
)

// controlServer accepts connections on the local control socket and runs a
// command per connection.
type controlServer struct {
	path string
	ln   net.Listener
	srv  *server
	log  *slog.Logger
}

// startControlSocket listens on path and serves control commands.
//
// A socket file with no listener behind it (a crashed server) is replaced; a
// live listener means another server is running with the same localstatedir,
// which is refused rather than silently taken over.
func startControlSocket(path string, srv *server, lg *slog.Logger) (*controlServer, error) {
	if err := probeControlSocket(path); err != nil {
		return nil, err
	}
	// The socket file itself is created by Listen with the umask applied; it
	// is chmodded below. The containing directory is 0700, so the window
	// between the two is not reachable by another user.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("removing the stale control socket: %w", err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", path, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("securing %s: %w", path, err)
	}

	c := &controlServer{path: path, ln: ln, srv: srv, log: lg}
	go c.serve()
	return c, nil
}

// Close stops accepting connections and removes the socket file.
func (c *controlServer) Close() error {
	err := c.ln.Close()
	if rmErr := os.Remove(c.path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && err == nil {
		err = rmErr
	}
	return err
}

// probeControlSocket reports whether path already has a live server behind it.
func probeControlSocket(path string) error {
	if _, err := os.Lstat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	conn, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		// A stale socket (the server died without cleaning up) refuses
		// connections, so replacing it is correct. Any other dial failure
		// still means nothing is listening behind it.
		return nil
	}
	_ = conn.Close()
	return fmt.Errorf("%s is already in use by another running server", path)
}

func (c *controlServer) serve() {
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			// Closed listener: shutdown.
			return
		}
		go c.handle(conn)
	}
}

// handle reads one request and writes one reply. Every outcome is a single
// line, so a client can read a reply without parsing framing.
func (c *controlServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	if err := checkPeerCredentials(conn); err != nil {
		fmt.Fprintf(conn, "error: %v\n", err)
		return
	}
	if err := conn.SetReadDeadline(time.Now().Add(controlRequestTimeout)); err != nil {
		return
	}
	line, err := bufio.NewReader(io.LimitReader(conn, controlMaxLine)).ReadString('\n')
	if err != nil && line == "" {
		return
	}
	c.log.Debug("control command", "request", strings.TrimSpace(line))
	if err := conn.SetDeadline(time.Now().Add(controlReplyTimeout)); err != nil {
		return
	}

	reply := c.dispatch(strings.TrimSpace(line))
	if _, err := fmt.Fprintf(conn, "%s\n", reply); err != nil {
		c.log.Debug("control reply failed", "error", err)
	}
}

// dispatch runs one command and returns the reply line, "ok" or "error: ...".
func (c *controlServer) dispatch(request string) string {
	fields := strings.Fields(request)
	if len(fields) == 0 {
		return "error: empty request"
	}
	switch fields[0] {
	case "ping":
		if len(fields) != 1 {
			return "error: ping takes no arguments"
		}
		return "ok"

	case "stop-grain":
		if len(fields) != 2 {
			return "error: usage: stop-grain <grain-id>"
		}
		grainID := types.GrainID(fields[1])
		// A grain with no container is already stopped, which is exactly the
		// state a backup needs; no row check is needed here.
		killed, found := c.srv.dropGrainRuntime(grainID)
		if found {
			killed.Wait()
			c.log.Info("grain stopped for a backup", "grain", string(grainID))
		}
		return "ok"

	case "stats":
		if len(fields) != 1 {
			return "error: usage: stats takes no arguments"
		}
		buf, err := json.Marshal(c.srv.Snapshot())
		if err != nil {
			return fmt.Sprintf("error: %v", err)
		}
		// json.Marshal emits no newlines, keeping the one-line protocol.
		return string(buf)

	default:
		return fmt.Sprintf("error: unknown command %q", fields[0])
	}
}

// checkPeerCredentials refuses a connection from a different user. The socket's
// 0600 mode already enforces that on the filesystem, but a socket file's mode
// is only checked at connect time and the directory could be misconfigured, so
// the kernel's answer (SO_PEERCRED) is the one that counts.
func checkPeerCredentials(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("not a unix socket connection")
	}
	rawConn, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var (
		cred    *unix.Ucred
		credErr error
	)
	if err := rawConn.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if cred == nil {
		return errors.New("no peer credentials")
	}
	uid := os.Geteuid()
	if int(cred.Uid) != uid && cred.Uid != 0 {
		return fmt.Errorf("control socket is restricted to the server's user (uid %d)", uid)
	}
	return nil
}
