package servermain

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/container"
)

// startTestControlSocket starts a control socket for srv in a temporary
// directory and returns its path.
func startTestControlSocket(t *testing.T, srv *server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "control.sock")
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctl, err := startControlSocket(path, srv, lg)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, ctl.Close())
	})
	return path
}

// controlRequest sends one command over the control socket and returns the
// reply line.
func controlRequest(t *testing.T, path, command string) string {
	t.Helper()
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = fmt.Fprintf(conn, "%s\n", command)
	require.NoError(t, err)
	line, err := bufio.NewReader(conn).ReadString('\n')
	require.NoError(t, err)
	return line[:len(line)-1]
}

// TestControlSocketStopsGrain covers M5-04 R3's server half: the CLI asks the
// server to stop a grain, the server drops the container and waits for it to
// exit before answering.
//
// The reply is the proof that Wait() ran: container.NewTestContainer's exited
// channel closes only when Kill is called, and the handler writes "ok" only
// after Wait returns.
func TestControlSocketStopsGrain(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	path := startTestControlSocket(t, srv)

	// The socket must not be readable by anyone else.
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())

	require.Equal(t, "ok", controlRequest(t, path, "ping"))
	require.Equal(t, "ok", controlRequest(t, path, "stop-grain grain123"))

	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		require.False(t, ok, "the container must be dropped from the server's state")
	})

	// Stopping a grain that is not running is not an error: a backup of an
	// idle server works the same way.
	require.Equal(t, "ok", controlRequest(t, path, "stop-grain grain123"))
}

// TestControlSocketRejectsUnknownCommand: a newer CLI must get a clear error
// rather than a dropped connection.
func TestControlSocketRejectsUnknownCommand(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	path := startTestControlSocket(t, srv)

	reply := controlRequest(t, path, "frobnicate")
	require.Contains(t, reply, "error:")
	require.Contains(t, reply, "frobnicate")
	require.Contains(t, controlRequest(t, path, "stop-grain"), "error: usage")
}

// TestControlSocketRefusesSecondServer: two servers sharing a localstatedir
// would both stop the same grains, so the second listener is refused.
func TestControlSocketRefusesSecondServer(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	path := startTestControlSocket(t, srv)

	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err := startControlSocket(path, srv, lg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "already in use")
}
