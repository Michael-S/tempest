package database

import (
	"database/sql"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ScheduledJob is one row of `scheduledJobs`: a callback an app asked the
// platform to run later (SandstormApi.schedule, M4-05).
//
// CallbackObjectID is the app's own object id, decoded from the row's
// canonical encoding. It is only meaningful to the app version that produced
// it; the scheduler treats a restore failure as "cancel this job".
type ScheduledJob struct {
	ID               int64
	GrainID          types.GrainID
	Name             string
	CallbackObjectID capnp.Struct
	// WhenNs and SlackNs are the app's one-shot request, kept so a periodic
	// re-arm can reason about the original scheduling intent. WhenNs is
	// zero for a periodic job.
	WhenNs  int64
	SlackNs int64
	// Period is a SchedulingPeriod name ("hourly", "daily", ...), or empty
	// for a one-shot job.
	Period    string
	NextRunNs int64
	// LastRunNs is zero when the job has never run.
	LastRunNs int64
	Failures  int
}

// InsertScheduledJob stores a new job and returns its row id. The job's ID
// field is ignored.
func (tx Tx) InsertScheduledJob(j ScheduledJob) (int64, error) {
	objectID, err := encodeCapnp(j.CallbackObjectID)
	if err != nil {
		return 0, exc.WrapError("InsertScheduledJob: encoding object id", err)
	}
	res, err := tx.sqlTx.Exec(
		`INSERT INTO scheduledJobs (
			grainId, name, callbackObjectId, whenNs, slackNs, period,
			nextRunNs, lastRunNs, failures
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.GrainID,
		j.Name,
		objectID,
		j.WhenNs,
		j.SlackNs,
		j.Period,
		j.NextRunNs,
		nullableInt64(j.LastRunNs),
		j.Failures,
	)
	if err != nil {
		return 0, exc.WrapError("InsertScheduledJob", err)
	}
	return res.LastInsertId()
}

// DueScheduledJobs returns the jobs whose nextRunNs is at or before now, oldest
// first. A malformed callback object id is an error, not a skipped row: the
// row was written by this code, and silently dropping it would leave a job the
// owner cannot see.
func (tx Tx) DueScheduledJobs(now time.Time) ([]ScheduledJob, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, grainId, name, callbackObjectId, whenNs, slackNs, period,
			nextRunNs, lastRunNs, failures
		FROM scheduledJobs
		WHERE nextRunNs <= ?
		ORDER BY nextRunNs, id`,
		now.UnixNano(),
	)
	if err != nil {
		return nil, exc.WrapError("DueScheduledJobs", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []ScheduledJob
	for rows.Next() {
		j, err := scanScheduledJob(rows)
		if err != nil {
			return nil, err
		}
		ret = append(ret, j)
	}
	return ret, exc.WrapError("DueScheduledJobs", rows.Err())
}

// ScheduledJobsForGrain lists a grain's jobs in due order. It is the
// inspection path for tests and the admin surface; the owner-facing UI is
// not part of M4-05.
func (tx Tx) ScheduledJobsForGrain(grainID types.GrainID) ([]ScheduledJob, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, grainId, name, callbackObjectId, whenNs, slackNs, period,
			nextRunNs, lastRunNs, failures
		FROM scheduledJobs
		WHERE grainId = ?
		ORDER BY nextRunNs, id`,
		grainID,
	)
	if err != nil {
		return nil, exc.WrapError("ScheduledJobsForGrain", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []ScheduledJob
	for rows.Next() {
		j, err := scanScheduledJob(rows)
		if err != nil {
			return nil, err
		}
		ret = append(ret, j)
	}
	return ret, exc.WrapError("ScheduledJobsForGrain", rows.Err())
}

// UpdateScheduledJobRun records one run attempt: the next time it is due, when
// it last ran, and the new consecutive-failure count. lastRunNs zero means
// "never ran".
func (tx Tx) UpdateScheduledJobRun(id int64, nextRunNs, lastRunNs int64, failures int) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE scheduledJobs
		SET nextRunNs = ?, lastRunNs = ?, failures = ?
		WHERE id = ?`,
		nextRunNs,
		nullableInt64(lastRunNs),
		failures,
		id,
	)
	return exc.WrapError("UpdateScheduledJobRun", err)
}

// CountScheduledJobsForObject counts the jobs still pointing at one app object
// id. A callback can be shared by several jobs (save() dedupes by object id),
// so the scheduler only forgets the saved capability when the last of them is
// gone.
func (tx Tx) CountScheduledJobsForObject(grainID types.GrainID, objectID capnp.Struct) (int, error) {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return 0, exc.WrapError("CountScheduledJobsForObject: encoding object id", err)
	}
	var n int
	err = tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM scheduledJobs
		WHERE grainId = ? AND callbackObjectId = ?`,
		grainID, oid,
	).Scan(&n)
	return n, exc.WrapError("CountScheduledJobsForObject", err)
}

// DeleteScheduledJob removes a job. It is idempotent.
func (tx Tx) DeleteScheduledJob(id int64) error {
	_, err := tx.sqlTx.Exec(`DELETE FROM scheduledJobs WHERE id = ?`, id)
	return exc.WrapError("DeleteScheduledJob", err)
}

func scanScheduledJob(rows *sql.Rows) (ScheduledJob, error) {
	var (
		j         ScheduledJob
		objectID  []byte
		lastRunNs sql.NullInt64
	)
	if err := rows.Scan(
		&j.ID, &j.GrainID, &j.Name, &objectID, &j.WhenNs, &j.SlackNs,
		&j.Period, &j.NextRunNs, &lastRunNs, &j.Failures,
	); err != nil {
		return ScheduledJob{}, exc.WrapError("scanScheduledJob", err)
	}
	oid, err := decodeCapnp[capnp.Struct](objectID)
	if err != nil {
		return ScheduledJob{}, exc.WrapError("scanScheduledJob: object id", err)
	}
	j.CallbackObjectID = oid
	if lastRunNs.Valid {
		j.LastRunNs = lastRunNs.Int64
	}
	return j, nil
}

func nullableInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}
