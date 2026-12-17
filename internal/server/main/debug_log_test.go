package servermain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// debugLogLine is a plain-Go copy of external.LogLine: capnp structs are only
// valid while their message is alive.
type debugLogLine struct {
	seq    uint64
	stream string
	text   string
	at     time.Time
}

// debugLogController wraps the controller impl in a client, so the test calls
// it the way the shell does (including the sinceSeq argument).
func debugLogController(t *testing.T, db database.DB, srv *server, cred types.Credential) external.UiView_Controller {
	t.Helper()
	ctrl := external.UiView_Controller_ServerToClient(restartController(t, db, srv, cred))
	t.Cleanup(ctrl.Release)
	return ctrl
}

func fetchDebugLogErr(t *testing.T, ctrl external.UiView_Controller, since uint64) ([]debugLogLine, uint64, error) {
	t.Helper()
	fut, rel := ctrl.GetDebugLog(context.Background(),
		func(p external.UiView_Controller_getDebugLog_Params) error {
			p.SetSinceSeq(since)
			return nil
		})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return nil, 0, err
	}
	list, err := res.Lines()
	if err != nil {
		return nil, 0, err
	}
	out := make([]debugLogLine, list.Len())
	for i := range out {
		item := list.At(i)
		text, err := item.Text()
		if err != nil {
			return nil, 0, err
		}
		stream, err := item.Stream()
		if err != nil {
			return nil, 0, err
		}
		out[i] = debugLogLine{
			seq:    item.Seq(),
			stream: stream,
			text:   text,
			at:     time.UnixMilli(int64(item.Time())),
		}
	}
	return out, res.NextSeq(), nil
}

func fetchDebugLog(t *testing.T, ctrl external.UiView_Controller, since uint64) ([]debugLogLine, uint64) {
	t.Helper()
	lines, next, err := fetchDebugLogErr(t, ctrl, since)
	require.NoError(t, err)
	return lines, next
}

func TestDebugLogCapturesAppOutput(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	ring := srv.logRing("grain123")
	_, _ = ring.WriteStream("stdout", []byte("app says hello\n"))
	_, _ = ring.WriteStream("stderr", []byte("app says boom\n"))
	_, _ = ring.WriteStream("stdout", []byte("partial"))

	ctrl := debugLogController(t, db, srv, cred)
	lines, next := fetchDebugLog(t, ctrl, 0)
	require.Len(t, lines, 2, "the unterminated line must not be returned yet")
	assert.Equal(t, "app says hello", lines[0].text)
	assert.Equal(t, "stdout", lines[0].stream)
	assert.Equal(t, "app says boom", lines[1].text)
	assert.Equal(t, "stderr", lines[1].stream)
	assert.Equal(t, uint64(1), lines[0].seq)
	assert.False(t, lines[0].at.IsZero(), "lines carry a timestamp")
	assert.Equal(t, uint64(2), next, "nextSeq is the seq the next line will get")

	// Polling with nextSeq returns only new output.
	_, _ = ring.WriteStream("stdout", []byte(" line\n"))
	fresh, next2 := fetchDebugLog(t, ctrl, next)
	require.Len(t, fresh, 1)
	assert.Equal(t, "partial line", fresh[0].text)
	assert.Equal(t, uint64(3), next2)

	empty, next3 := fetchDebugLog(t, ctrl, next2)
	assert.Empty(t, empty)
	assert.Equal(t, next2, next3)
}

func TestDebugLogRequiresOwner(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	// bob is a shared viewer: he holds a grant, but he is not the owner and
	// not an admin.
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	_, _ = srv.logRing("grain123").WriteStream("stdout", []byte("secret output\n"))

	ctrl := debugLogController(t, db, srv, bobCred)
	_, _, err := fetchDebugLogErr(t, ctrl, 0)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNoAccess),
		"a non-owner must not read the debug log, got %v", err)
}

func TestDebugLogSurvivesRestart(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	// A running container for the grain, so Restart actually stops one.
	installFakeContainer(srv, &fakeMainView{permissionCount: 1})

	_, _ = srv.logRing("grain123").WriteStream("stdout", []byte("crashed before restart\n"))

	ctrl := debugLogController(t, db, srv, cred)
	require.NoError(t, restartController(t, db, srv, cred).Restart(
		context.Background(), external.UiView_Controller_restart{}))

	lines, _ := fetchDebugLog(t, ctrl, 0)
	require.Len(t, lines, 1, "a restart must not drop the log")
	assert.Equal(t, "crashed before restart", lines[0].text)
}

func TestTrashDropsDebugLog(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	_, _ = srv.logRing("grain123").WriteStream("stdout", []byte("old output\n"))

	ctrl := debugLogController(t, db, srv, cred)
	trashFut, trashRel := ctrl.Trash(context.Background(), nil)
	defer trashRel()
	_, err := trashFut.Struct()
	require.NoError(t, err)

	lines, _ := srv.logRing("grain123").Lines(0)
	assert.Empty(t, lines, "trashing a grain must drop its debug log")
}
