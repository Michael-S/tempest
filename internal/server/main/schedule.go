package servermain

import (
	"context"
	"errors"
	"math/rand"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	// scheduleTick is how often the scheduler looks for due jobs.
	scheduleTick = 30 * time.Second

	// minimumSchedulingSlackNs is grain.capnp's minimumSchedulingSlack: the
	// smallest explicit one-shot slack the app may ask for (5 minutes).
	minimumSchedulingSlackNs = int64(300 * time.Second)

	// scheduledJobMaxFailures is how many consecutive non-disconnected
	// failures end a job. Around the threshold the owner is told once and
	// the job is deleted: a callback that cannot run will not start
	// working by being retried forever.
	scheduledJobMaxFailures = 5

	// scheduledJobRetryBase is the first backoff step for a "disconnected"
	// failure (the grain went away mid-call). It doubles per failure.
	scheduledJobRetryBase = 60 * time.Second
	scheduledJobRetryMax  = time.Hour

	// scheduledJobRunTimeout bounds one callback run. The app may still be
	// working when it expires, so the job is retried like any other
	// failure.
	scheduledJobRunTimeout = 5 * time.Minute

	// jobStaggerDefault is the pause between two due jobs in one tick: their
	// containers must not all start in the same instant.
	jobStaggerDefault = 2 * time.Second
)

// Schedule implements SandstormApi.schedule (M4-05 R5).
//
// The callback is persisted exactly as save() would persist it, so the
// scheduler can later ask MainView.restore for it; the row then records the
// object id, not a capability (the database cannot hold one).
func (api sandstormApiImpl) Schedule(ctx context.Context, p grain.SandstormApi_schedule) error {
	job := p.Args()
	cb := job.Callback()
	if !cb.IsValid() {
		return exc.New(exc.Failed, "SandstormApi.schedule", "no callback to schedule")
	}
	name, err := localizedDefaultText(func() (util.LocalizedText, error) { return job.Name() })
	if err != nil {
		return exc.WrapError("SandstormApi.schedule", err)
	}

	objectID, _, err := api.savePersistentCap(ctx, capnp.Client(cb.AddRef()), name)
	if err != nil {
		return exc.WrapError("SandstormApi.schedule", err)
	}

	now := time.Now()
	row := database.ScheduledJob{
		GrainID:          api.grainID,
		Name:             name,
		CallbackObjectID: objectID,
	}
	sched := job.Schedule()
	switch sched.Which() {
	case grain.ScheduledJob_schedule_Which_oneShot:
		oneShot := sched.OneShot()
		when := oneShot.When()
		slack := int64(oneShot.Slack())
		if slack == 0 {
			// grain.capnp: zero means 1/8 of the distance to `when`, so a
			// far-future job gets a wider window. A target in the past is
			// due immediately, not "invalid".
			slack = (when - now.UnixNano()) / 8
			if slack < 0 {
				slack = 0
			}
		} else if slack < minimumSchedulingSlackNs {
			// Only an explicit slack is subject to the minimum; zero is
			// the documented adaptive value.
			return exc.New(exc.Failed, "SandstormApi.schedule",
				"scheduling slack is below the 5 minute minimum")
		}
		row.WhenNs = when
		row.SlackNs = slack
		// The job may run anywhere in [when, when+slack). Spread it out
		// so a thousand jobs asked for midnight do not all fire at once.
		row.NextRunNs = when
		if slack > 0 {
			row.NextRunNs = when + randInt63n(slack)
		}
	case grain.ScheduledJob_schedule_Which_periodic:
		period, ok := periodDuration(sched.Periodic())
		if !ok {
			return exc.New(exc.Failed, "SandstormApi.schedule", "unknown scheduling period")
		}
		row.Period = period.name
		// Sandstorm guarantees one run per period, not exact phase, so
		// the first run is one full period out.
		row.NextRunNs = now.Add(period.d).UnixNano()
	default:
		return exc.New(exc.Failed, "SandstormApi.schedule", "no schedule was set")
	}

	tx, err := api.db.BeginWriteTx(ctx)
	if err != nil {
		return exc.WrapError("SandstormApi.schedule", err)
	}
	defer tx.Rollback()
	if _, err := tx.InsertScheduledJob(row); err != nil {
		return exc.WrapError("SandstormApi.schedule", err)
	}
	if err := tx.Commit(); err != nil {
		return exc.WrapError("SandstormApi.schedule", err)
	}
	if api.log != nil {
		api.log.Debug("scheduled a job",
			"grainId", api.grainID, "name", name, "period", row.Period,
			"nextRun", time.Unix(0, row.NextRunNs))
	}
	return nil
}

// randInt63n is a seam so tests can make the one-shot slack deterministic.
var randInt63n = func(n int64) int64 { return rand.Int63n(n) } //nolint:gosec // scheduling jitter, not security-sensitive

type schedulingPeriod struct {
	name string
	d    time.Duration
}

// periodDuration maps the schema enum to an interval. The calendar-shaped
// periods use fixed lengths: a job that says "monthly" is guaranteed one run
// per period, and the exact phase is not part of the contract.
func periodDuration(p grain.SchedulingPeriod) (schedulingPeriod, bool) {
	switch p {
	case grain.SchedulingPeriod_hourly:
		return schedulingPeriod{"hourly", time.Hour}, true
	case grain.SchedulingPeriod_daily:
		return schedulingPeriod{"daily", 24 * time.Hour}, true
	case grain.SchedulingPeriod_weekly:
		return schedulingPeriod{"weekly", 7 * 24 * time.Hour}, true
	case grain.SchedulingPeriod_monthly:
		return schedulingPeriod{"monthly", 30 * 24 * time.Hour}, true
	case grain.SchedulingPeriod_annually:
		return schedulingPeriod{"annually", 365 * 24 * time.Hour}, true
	default:
		return schedulingPeriod{}, false
	}
}

func localizedDefaultText(get func() (util.LocalizedText, error)) (string, error) {
	lt, err := get()
	if err != nil {
		return "", err
	}
	if !lt.IsValid() {
		return "", nil
	}
	text, err := lt.DefaultText()
	if err != nil {
		return "", nil
	}
	return text, nil
}

// scheduleLoop runs due jobs until ctx is canceled. It reads the database each
// tick, which is what makes a scheduled job survive a server restart (R7).
func (s *server) scheduleLoop(ctx context.Context) {
	defer close(s.scheduleDone)
	t := time.NewTicker(s.scheduleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.runDueJobs(now)
		}
	}
}

// runDueJobs runs every job that is due at now. Jobs run one at a time, with a
// short stagger between them so starting their containers does not hit the
// launcher in a burst (Pitfalls).
func (s *server) runDueJobs(now time.Time) {
	jobs, err := s.dueScheduledJobs(now)
	if err != nil {
		s.log.Error("listing scheduled jobs", "err", err)
		return
	}
	for i, job := range jobs {
		if i > 0 && s.jobStagger > 0 {
			time.Sleep(s.jobStagger)
		}
		s.runScheduledJob(job, now)
	}
}

func (s *server) dueScheduledJobs(now time.Time) ([]database.ScheduledJob, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.DueScheduledJobs(now)
}

// runScheduledJob restores the job's callback from the running app and calls
// it. All outcomes are recorded on the row: a one-shot job is deleted after it
// runs, a periodic job is re-armed, and a failing job backs off or is deleted.
func (s *server) runScheduledJob(job database.ScheduledJob, now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), scheduledJobRunTimeout)
	defer cancel()

	trashed, err := s.grainTrashed(job.GrainID)
	if err != nil {
		if errors.Is(err, ErrNoAccess) {
			// The grain row is gone: the job has nothing to run against.
			s.deleteScheduledJob(job, "grain no longer exists")
			return
		}
		s.log.Error("scheduled job: checking grain", "grain", job.GrainID, "job", job.ID, "err", err)
		return
	}
	if trashed {
		// Leave the row alone: a restore within the retention window should
		// bring the schedule back with the grain. A purge deletes both.
		s.log.Debug("scheduled job skipped: grain is in the trash",
			"grain", job.GrainID, "job", job.ID)
		return
	}

	// A running job is activity for the grain: the standby sweep must not
	// suspend the container mid-job (M17-10 R2), and the job wakes a sleeping
	// grain through grainMainView below.
	endStandby := s.beginGrainActivity(job.GrainID)
	defer endStandby()

	view, err := s.grainMainView(ctx, job.GrainID)
	if err != nil {
		// The container could not be started. This is not the app's fault,
		// so it is not a callback failure; retry on a later tick.
		s.log.Error("scheduled job: starting the grain", "grain", job.GrainID, "job", job.ID, "err", err)
		return
	}
	defer view.Release()

	restoreFut, restoreRel := view.Restore(ctx, func(params grain.MainView_restore_Params) error {
		return params.SetObjectId(job.CallbackObjectID.ToPtr())
	})
	defer restoreRel()
	restoreRes, err := restoreFut.Struct()
	if err != nil {
		if isDisconnected(err) {
			s.backOffScheduledJob(job, now, err)
			return
		}
		// The app no longer accepts the object id: typically the grain was
		// upgraded and the old object is gone (Pitfalls). Cancel the job
		// instead of retrying an id that can never restore.
		s.deleteScheduledJob(job, "the app could not restore the callback: "+err.Error())
		return
	}
	cb := grain.ScheduledJob_Callback(restoreRes.Cap())
	if !cb.IsValid() {
		s.deleteScheduledJob(job, "the app restored no callback")
		return
	}
	defer cb.Release()

	runFut, runRel := cb.Run(ctx, nil)
	defer runRel()
	runRes, err := runFut.Struct()
	if err != nil {
		if isDisconnected(err) {
			s.backOffScheduledJob(job, now, err)
			return
		}
		s.failScheduledJob(job, now, err)
		return
	}
	if runRes.CancelFutureRuns() {
		s.deleteScheduledJob(job, "the app cancelled future runs")
		return
	}
	if job.Period == "" {
		s.deleteScheduledJob(job, "one-shot job ran")
		return
	}
	period, ok := periodForName(job.Period)
	if !ok {
		s.deleteScheduledJob(job, "unknown period "+job.Period)
		return
	}
	s.updateScheduledJob(job.ID, now.Add(period).UnixNano(), now.UnixNano(), 0)
}

// backOffScheduledJob retries a job whose callback reported a disconnected
// exception, doubling the delay each time up to an hour. A disconnected
// callback is not a failure of the job: the app went away mid-call.
func (s *server) backOffScheduledJob(job database.ScheduledJob, now time.Time, cause error) {
	delay := scheduledJobRetryBase << uint(job.Failures)
	if delay <= 0 || delay > scheduledJobRetryMax {
		delay = scheduledJobRetryMax
	}
	s.log.Debug("scheduled job disconnected; retrying",
		"grain", job.GrainID, "job", job.ID, "retryIn", delay, "err", cause)
	s.updateScheduledJob(job.ID, now.Add(delay).UnixNano(), now.UnixNano(), job.Failures+1)
}

// failScheduledJob counts a real failure. After scheduledJobMaxFailures, the
// owner gets one activity entry naming the job and the job is deleted.
//
// M4-06b owns ongoing notifications and would be the richer surface here; an
// activity row uses the table M4-06a already ships, so the owner learns about
// it today.
func (s *server) failScheduledJob(job database.ScheduledJob, now time.Time, cause error) {
	failures := job.Failures + 1
	if failures < scheduledJobMaxFailures {
		s.log.Warn("scheduled job failed; will retry",
			"grain", job.GrainID, "job", job.ID, "failures", failures, "err", cause)
		delay := scheduledJobRetryBase << uint(failures-1)
		if delay <= 0 || delay > scheduledJobRetryMax {
			delay = scheduledJobRetryMax
		}
		s.updateScheduledJob(job.ID, now.Add(delay).UnixNano(), now.UnixNano(), failures)
		return
	}
	s.log.Error("scheduled job failed too many times; dropping it",
		"grain", job.GrainID, "job", job.ID, "failures", failures, "err", cause)
	s.notifyJobDropped(job, cause)
	s.deleteScheduledJob(job, "too many failures")
}

// notifyJobDropped records one activity row for the grain owner. Failure to
// record is logged, not fatal: the job is already gone.
func (s *server) notifyJobDropped(job database.ScheduledJob, cause error) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Warn("notifying the owner of a dropped job", "err", err)
		return
	}
	defer tx.Rollback()
	owner, err := tx.GrainOwner(job.GrainID)
	if err != nil {
		s.log.Warn("notifying the owner of a dropped job", "err", err)
		return
	}
	err = tx.InsertActivity(database.NewActivity{
		GrainID:   job.GrainID,
		AccountID: owner,
		TypeID:    0,
		Title:     "Scheduled job dropped: " + job.Name,
		Body:      cause.Error(),
		CreatedAt: time.Now(),
	})
	if err != nil {
		s.log.Warn("notifying the owner of a dropped job", "err", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Warn("notifying the owner of a dropped job", "err", err)
	}
}

func (s *server) updateScheduledJob(id int64, nextRunNs, lastRunNs int64, failures int) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("updating scheduled job", "job", id, "err", err)
		return
	}
	defer tx.Rollback()
	if err := tx.UpdateScheduledJobRun(id, nextRunNs, lastRunNs, failures); err != nil {
		s.log.Error("updating scheduled job", "job", id, "err", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("updating scheduled job", "job", id, "err", err)
	}
}

// deleteScheduledJob removes the row, and the saved callback with it when no
// other job still refers to that object. Otherwise a one-shot job would leave a
// saved capability the owner keeps seeing in the grain's capability list.
func (s *server) deleteScheduledJob(job database.ScheduledJob, reason string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("deleting scheduled job", "job", job.ID, "err", err)
		return
	}
	defer tx.Rollback()
	if err := tx.DeleteScheduledJob(job.ID); err != nil {
		s.log.Error("deleting scheduled job", "job", job.ID, "err", err)
		return
	}
	if job.CallbackObjectID.IsValid() {
		n, err := tx.CountScheduledJobsForObject(job.GrainID, job.CallbackObjectID)
		if err != nil {
			s.log.Error("deleting scheduled job", "job", job.ID, "err", err)
			return
		}
		if n == 0 {
			if _, err := tx.DeleteRefsToObject(job.GrainID, job.CallbackObjectID); err != nil {
				s.log.Error("deleting scheduled job's saved callback", "job", job.ID, "err", err)
				return
			}
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("deleting scheduled job", "job", job.ID, "err", err)
		return
	}
	s.log.Debug("deleted scheduled job", "job", job.ID, "reason", reason)
}

func periodForName(name string) (time.Duration, bool) {
	switch name {
	case "hourly":
		return time.Hour, true
	case "daily":
		return 24 * time.Hour, true
	case "weekly":
		return 7 * 24 * time.Hour, true
	case "monthly":
		return 30 * 24 * time.Hour, true
	case "annually":
		return 365 * 24 * time.Hour, true
	default:
		return 0, false
	}
}

// isDisconnected reports whether err is a capnp DISCONNECTED exception: the
// app went away mid-call, which is a retry, not a failed job.
func isDisconnected(err error) bool {
	return exc.TypeOf(err) == exc.Disconnected
}

// grainMainView returns the grain's MainView, starting the container if it is
// not running. The caller owns the returned client.
func (s *server) grainMainView(ctx context.Context, grainID types.GrainID) (grain.MainView, error) {
	var (
		view grain.MainView
		err  error
	)
	s.state.With(func(st *serverState) {
		var c container.Container
		c, err = st.containers.Get(ctx, s.log, s.db, grainID)
		if err != nil {
			return
		}
		view = grain.MainView(c.Bootstrap.AddRef())
	})
	return view, err
}
