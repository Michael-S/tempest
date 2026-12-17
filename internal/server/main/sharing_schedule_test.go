package servermain

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	cpserver "capnproto.org/go/capnp/v3/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newGrainAPI builds the per-grain SandstormApi the way ContainerSet.Start
// does, wired to a real server so the stay-awake registry is shared.
func newGrainAPI(srv *server, store session.Store, grainID types.GrainID) grain.SandstormApi {
	return grain.SandstormApi_ServerToClient(sandstormApiImpl{
		db:         srv.db,
		sessions:   store,
		grainID:    grainID,
		view:       &grainMainView{},
		stayAwakes: srv.stayAwakes,
		log:        testLogger(),
	})
}

// ---- shareView / shareCap (M4-05 R1, R2) -----------------------------------

// shareView calls the RPC and copies the two capabilities out of the results
// (the results message is recycled when the call ends). The caller releases
// both.
func shareView(t *testing.T, api grain.SandstormApi, view grain.UiView) (grain.UiView, grain.ViewSharingLink) {
	t.Helper()
	fut, rel := api.ShareView(context.Background(), func(p grain.SandstormApi_shareView_Params) error {
		// SetView takes ownership of the client it is handed.
		return p.SetView(view.AddRef())
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	shared := grain.UiView{}
	if res.HasSharedView() {
		shared = res.SharedView().AddRef()
	}
	link := grain.ViewSharingLink{}
	if res.HasLink() {
		link = res.Link().AddRef()
	}
	return shared, link
}

// roleAssignmentInfo is a plain-Go copy of a ViewSharingLink.RoleAssignment,
// safe to read after the RPC's results message is gone.
type roleAssignmentInfo struct {
	allAccess bool
	remove    []bool
}

func roleAssignmentOf(t *testing.T, link grain.ViewSharingLink) roleAssignmentInfo {
	t.Helper()
	fut, rel := link.GetRoleAssignment(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	assignable := res.Var()
	fut2, rel2 := assignable.Get(context.Background(), nil)
	defer rel2()
	getRes, err := fut2.Struct()
	require.NoError(t, err)
	ptr, err := getRes.Value()
	require.NoError(t, err)
	ra := grain.ViewSharingLink_RoleAssignment{}.DecodeFromPtr(ptr)
	info := roleAssignmentInfo{
		allAccess: ra.Which() == grain.ViewSharingLink_RoleAssignment_Which_allAccess,
	}
	remove, err := ra.RemovePermissions()
	require.NoError(t, err)
	info.remove = make([]bool, remove.Len())
	for i := range info.remove {
		info.remove[i] = remove.At(i)
	}
	return info
}

func petnameOf(t *testing.T, link grain.ViewSharingLink) string {
	t.Helper()
	petFut, petRel := link.GetPetname(context.Background(), nil)
	defer petRel()
	petRes, err := petFut.Struct()
	require.NoError(t, err)
	name := petRes.Name().AddRef()
	defer name.Release()
	fut, rel := name.Get(context.Background(), nil)
	defer rel()
	getRes, err := fut.Struct()
	require.NoError(t, err)
	ptr, err := getRes.Value()
	require.NoError(t, err)
	title, err := util.LocalizedText{}.DecodeFromPtr(ptr).DefaultText()
	require.NoError(t, err)
	return title
}

func TestShareViewCreatesTokenWithCallerPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view := grain.UiView(grain.MainView_ServerToClient(&fakeMainView{permissionCount: 2, appTitle: "Boards"}))
	shared, link := shareView(t, api, view)
	defer shared.Release()
	defer link.Release()

	require.True(t, shared.IsValid(), "shareView must hand back the view")
	assert.True(t, shared.IsSame(view),
		"shareView returns the same UiView capability, not a wrapper")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	tokens, err := tx.SharingTokensForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, tokens, 1)
	assert.Equal(t, []bool{true, true}, tokens[0].Permissions,
		"the app's own view grants every permission it advertises")
	assert.Equal(t, "Shared by Boards", tokens[0].Note)
}

func TestShareViewAppliesDeniedPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view := grain.UiView(grain.MainView_ServerToClient(&fakeMainView{
		permissionCount: 3,
		denied:          []bool{false, true, false},
	}))
	shared, link := shareView(t, api, view)
	shared.Release()
	link.Release()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	tokens, err := tx.SharingTokensForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, tokens, 1)
	assert.Equal(t, []bool{true, false, true}, tokens[0].Permissions,
		"a sub-view's deniedPermissions are removed from the link")
}

func TestShareViewLinkRoleAssignment(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view := grain.UiView(grain.MainView_ServerToClient(&fakeMainView{permissionCount: 2, appTitle: "Boards"}))
	shared, link := shareView(t, api, view)
	shared.Release()
	defer link.Release()
	require.True(t, link.IsValid())

	ra := roleAssignmentOf(t, link)
	assert.True(t, ra.allAccess,
		"a view with no denied permissions is shared with full access")

	assert.Equal(t, "Boards", petnameOf(t, link), "the petname is the view's app title")
}

func TestShareViewLinkDropsRevokesToken(t *testing.T) {
	// On-disk: revocation runs from the link capability's Shutdown goroutine,
	// which opens its own connection; ":memory:" gives every connection a
	// separate empty database.
	db, _ := openTestDBFile(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view := grain.UiView(grain.MainView_ServerToClient(&fakeMainView{permissionCount: 1}))
	shared, link := shareView(t, api, view)
	shared.Release()
	link.Release()

	// The in-process client still holds the server; dropping every reference
	// triggers Shutdown. Syncing with a no-op call is not available, so poll
	// briefly for the revocation the schema promises.
	deadline := time.Now().Add(2 * time.Second)
	for {
		tx, err := db.Begin()
		require.NoError(t, err)
		tokens, err := tx.SharingTokensForGrain("grain123")
		tx.Rollback()
		require.NoError(t, err)
		if len(tokens) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dropping the link must revoke the sharing token")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShareCapReturnsUnimplementedWithMessage(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fut, rel := api.ShareCap(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.Equal(t, exc.Unimplemented, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "offer",
		"the refusal must point at SessionContext.offer")
}

// ---- stayAwake (M4-05 R3) --------------------------------------------------

type fakeOngoingNotification struct {
	cancelled int32
}

func (f *fakeOngoingNotification) Cancel(context.Context, activity.OngoingNotification_cancel) error {
	atomic.AddInt32(&f.cancelled, 1)
	return nil
}

func callStayAwake(t *testing.T, api grain.SandstormApi, notif activity.OngoingNotification, caption string) util.Handle {
	t.Helper()
	fut, rel := api.StayAwake(context.Background(), func(p grain.SandstormApi_stayAwake_Params) error {
		displayInfo, err := p.NewDisplayInfo()
		if err != nil {
			return err
		}
		c, err := displayInfo.NewCaption()
		if err != nil {
			return err
		}
		if err := c.SetDefaultText(caption); err != nil {
			return err
		}
		return p.SetNotification(notif)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	handle := res.Handle().AddRef()
	require.True(t, handle.IsValid())
	return handle
}

func TestStayAwakeHandleKeepsCount(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	first := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(&fakeOngoingNotification{}), "recording")
	assert.Equal(t, 1, srv.stayAwakes.count("grain123"))

	second := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(&fakeOngoingNotification{}), "syncing")
	assert.Equal(t, 2, srv.stayAwakes.count("grain123"),
		"each stayAwake call holds one keepalive")

	infos := srv.stayAwakes.notifications()
	assert.Len(t, infos, 2)
	assert.Equal(t, "grain123", string(infos[0].GrainID))

	first.Release()
	second.Release()
}

func TestReleaseDecrements(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	keepalive := newKeepaliveRegistry()
	id1, err := keepalive.acquire("grain123")
	require.NoError(t, err)
	id2, err := keepalive.acquire("grain123")
	require.NoError(t, err)
	assert.Equal(t, 2, keepalive.count("grain123"))

	keepalive.release(id1)
	assert.Equal(t, 1, keepalive.count("grain123"))
	keepalive.release(id2)
	assert.Equal(t, 0, keepalive.count("grain123"))
	keepalive.release(id2) // idempotent
	assert.Equal(t, 0, keepalive.count("grain123"))
}

func TestStayAwakeCancelViaNotification(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	notif := &fakeOngoingNotification{}
	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(notif), "recording")
	defer handle.Release()
	require.Equal(t, 1, srv.stayAwakes.count("grain123"))

	infos := srv.stayAwakes.notifications()
	require.Len(t, infos, 1)
	srv.stayAwakes.cancel(infos[0].ID)

	assert.Equal(t, int32(1), atomic.LoadInt32(&notif.cancelled),
		"cancelling the notification tells the app")
	assert.Equal(t, 0, srv.stayAwakes.count("grain123"),
		"cancelling releases the keepalive")

	// The app then drops its handle; that must not double-decrement.
	handle.Release()
	assert.Equal(t, 0, srv.stayAwakes.count("grain123"))
}

func TestStayAwakeSafetyExpiry(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	ka := newKeepaliveRegistry()
	reg := newStayAwakeRegistry(testLogger(), ka, db)
	notif := activity.OngoingNotification_ServerToClient(&fakeOngoingNotification{})
	_, err := reg.register("grain123", "id_alice", "recording", notif)
	require.NoError(t, err)
	require.Equal(t, 1, reg.count("grain123"))

	reg.expireStale(time.Now().Add(stayAwakeSafetyExpiry + time.Minute))
	assert.Equal(t, 0, reg.count("grain123"),
		"a handle held past the safety expiry is released")
}

// ---- schedule (M4-05 R5, R7) ----------------------------------------------

// fakeScheduledCallback answers both AppPersistent (so schedule can persist
// it) and ScheduledJob.Callback (so the scheduler can run it).
type fakeScheduledCallback struct {
	marker     uint64
	ran        int32
	cancelNext bool
	runErr     error

	mu   sync.Mutex
	last uint64
}

func (f *fakeScheduledCallback) Save(_ context.Context, p grain.AppPersistent_save) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	oid, err := capnp.NewStruct(results.Segment(), capnp.ObjectSize{DataSize: 8})
	if err != nil {
		return err
	}
	oid.SetUint64(0, f.marker)
	if err := results.SetObjectId(oid.ToPtr()); err != nil {
		return err
	}
	label, err := util.NewLocalizedText(results.Segment())
	if err != nil {
		return err
	}
	if err := label.SetDefaultText("job callback"); err != nil {
		return err
	}
	return results.SetLabel(label)
}

func (f *fakeScheduledCallback) Run(_ context.Context, p grain.ScheduledJob_Callback_run) error {
	f.mu.Lock()
	f.last = f.marker
	f.mu.Unlock()
	atomic.AddInt32(&f.ran, 1)
	if f.runErr != nil {
		return f.runErr
	}
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	results.SetCancelFutureRuns(f.cancelNext)
	return nil
}

func (f *fakeScheduledCallback) runCount() int {
	return int(atomic.LoadInt32(&f.ran))
}

// newScheduledCallbackClient serves one fake as both AppPersistent and
// ScheduledJob.Callback, which is what grain.capnp requires of a job callback.
func newScheduledCallbackClient(f *fakeScheduledCallback) grain.ScheduledJob_Callback {
	srv := cpserver.New(
		grain.AppPersistent_Methods(grain.ScheduledJob_Callback_Methods(nil, f), f),
		f, nil)
	return grain.ScheduledJob_Callback(capnp.NewClient(srv))
}

func scheduleOneShot(t *testing.T, api grain.SandstormApi, cb grain.ScheduledJob_Callback, when time.Time, slack time.Duration) {
	t.Helper()
	fut, rel := api.Schedule(context.Background(), func(job grain.ScheduledJob) error {
		name, err := job.NewName()
		if err != nil {
			return err
		}
		if err := name.SetDefaultText("test job"); err != nil {
			return err
		}
		if err := job.SetCallback(cb.AddRef()); err != nil {
			return err
		}
		sched := job.Schedule()
		sched.SetOneShot()
		oneShot := sched.OneShot()
		oneShot.SetWhen(when.UnixNano())
		oneShot.SetSlack(uint64(slack))
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

func schedulePeriodic(t *testing.T, api grain.SandstormApi, cb grain.ScheduledJob_Callback, period grain.SchedulingPeriod) {
	t.Helper()
	fut, rel := api.Schedule(context.Background(), func(job grain.ScheduledJob) error {
		name, err := job.NewName()
		if err != nil {
			return err
		}
		if err := name.SetDefaultText("digest"); err != nil {
			return err
		}
		if err := job.SetCallback(cb.AddRef()); err != nil {
			return err
		}
		job.Schedule().SetPeriodic(period)
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

func grainJobs(t *testing.T, db database.DB, grainID types.GrainID) []database.ScheduledJob {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	jobs, err := tx.ScheduledJobsForGrain(grainID)
	require.NoError(t, err)
	return jobs
}

// installScheduledCallback points the server's fake container at view, whose
// restore returns the job callback client.
func installScheduledCallback(srv *server, view *fakeMainView, cb grain.ScheduledJob_Callback) {
	view.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		return capnp.Client(cb.AddRef()), nil
	}
	installFakeContainer(srv, view)
	srv.jobStagger = 0
}

func TestScheduleOneShotRunsAndDeletes(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fake := &fakeScheduledCallback{marker: 7}
	cb := newScheduledCallbackClient(fake)
	defer cb.Release()
	view := &fakeMainView{}
	installScheduledCallback(srv, view, cb)

	now := time.Now()
	scheduleOneShot(t, api, cb, now.Add(-time.Minute), 5*time.Minute)
	require.Len(t, grainJobs(t, db, "grain123"), 1)

	// The one-shot's slack window is five minutes, so it becomes due at
	// some point up to four minutes from now.
	srv.runDueJobs(now.Add(10 * time.Minute))

	assert.Equal(t, 1, fake.runCount(), "the callback ran once")
	assert.Empty(t, grainJobs(t, db, "grain123"),
		"a one-shot job deletes itself after running")
}

func TestSchedulePeriodicReschedules(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fake := &fakeScheduledCallback{marker: 8}
	cb := newScheduledCallbackClient(fake)
	defer cb.Release()
	view := &fakeMainView{}
	installScheduledCallback(srv, view, cb)

	now := time.Now()
	schedulePeriodic(t, api, cb, grain.SchedulingPeriod_daily)
	jobs := grainJobs(t, db, "grain123")
	require.Len(t, jobs, 1)
	assert.Equal(t, "daily", jobs[0].Period)
	assert.Greater(t, jobs[0].NextRunNs, now.Add(23*time.Hour).UnixNano())

	srv.runDueJobs(now.Add(25 * time.Hour))

	assert.Equal(t, 1, fake.runCount())
	jobs = grainJobs(t, db, "grain123")
	require.Len(t, jobs, 1, "a periodic job stays scheduled")
	assert.NotZero(t, jobs[0].LastRunNs)
	assert.Greater(t, jobs[0].NextRunNs, now.Add(25*time.Hour).UnixNano(),
		"the next run is one period after this one")
}

func TestScheduleCancelFutureRuns(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fake := &fakeScheduledCallback{marker: 9, cancelNext: true}
	cb := newScheduledCallbackClient(fake)
	defer cb.Release()
	view := &fakeMainView{}
	installScheduledCallback(srv, view, cb)

	now := time.Now()
	schedulePeriodic(t, api, cb, grain.SchedulingPeriod_hourly)
	srv.runDueJobs(now.Add(2 * time.Hour))

	assert.Equal(t, 1, fake.runCount())
	assert.Empty(t, grainJobs(t, db, "grain123"),
		"cancelFutureRuns deletes the job")
}

func TestScheduleSurvivesRestart(t *testing.T) {
	db, path := openTestDBFile(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")

	fake := &fakeScheduledCallback{marker: 10}
	cb := newScheduledCallbackClient(fake)
	now := time.Now()
	scheduleOneShot(t, api, cb, now.Add(-time.Minute), 5*time.Minute)
	api.Release()
	cb.Release()
	srv.Release()

	// A new process reopens the database: the job must be found from the
	// table, not from memory.
	db2 := reopenTestDB(t, path)
	defer func() { _ = db2.Close() }()
	srv2, _ := newTestServer(t, db2)
	defer srv2.Release()
	fake2 := &fakeScheduledCallback{marker: 10}
	cb2 := newScheduledCallbackClient(fake2)
	defer cb2.Release()
	view := &fakeMainView{}
	installScheduledCallback(srv2, view, cb2)

	srv2.runDueJobs(now.Add(10 * time.Minute))

	assert.Equal(t, 1, fake2.runCount(), "the job survived the restart")
	assert.Empty(t, grainJobs(t, db2, "grain123"))
}

func TestScheduleMinimumSlackRejected(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fake := &fakeScheduledCallback{marker: 11}
	cb := newScheduledCallbackClient(fake)
	defer cb.Release()

	fut, rel := api.Schedule(context.Background(), func(job grain.ScheduledJob) error {
		name, err := job.NewName()
		if err != nil {
			return err
		}
		if err := name.SetDefaultText("too precise"); err != nil {
			return err
		}
		if err := job.SetCallback(cb.AddRef()); err != nil {
			return err
		}
		sched := job.Schedule()
		sched.SetOneShot()
		oneShot := sched.OneShot()
		oneShot.SetWhen(time.Now().Add(time.Hour).UnixNano())
		oneShot.SetSlack(uint64(time.Minute)) // below the 5 minute minimum
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "slack"),
		"the refusal names the slack: %v", err)
	assert.Empty(t, grainJobs(t, db, "grain123"))
}
