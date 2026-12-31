package database

import (
	"database/sql"
	"errors"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// GrainDiskRecord is one grain's disk quota state (M6-05b): the per-grain
// quota override (empty = NULL, use the server default), the last measured
// usage, whether that measurement is over the effective limit, and the
// filesystem project quota id (0 = none assigned).
type GrainDiskRecord struct {
	ID            types.GrainID
	DiskQuota     string
	DiskUsed      uint64
	DiskOverQuota bool
	ProjectID     int64
}

// GrainDisk returns one grain's disk quota state. A grain with no row is
// ErrNoSuchGrain.
func (tx Tx) GrainDisk(grainID types.GrainID) (GrainDiskRecord, error) {
	var (
		rec       GrainDiskRecord
		quota     sql.NullString
		projectID sql.NullInt64
	)
	err := tx.sqlTx.QueryRow(
		`SELECT id, diskQuota, diskUsed, diskOverQuota, projectId FROM grains WHERE id = ?`,
		grainID,
	).Scan(&rec.ID, &quota, &rec.DiskUsed, &rec.DiskOverQuota, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return GrainDiskRecord{}, ErrNoSuchGrain
	}
	if err != nil {
		return GrainDiskRecord{}, exc.WrapError("GrainDisk", err)
	}
	rec.DiskQuota = quota.String
	rec.ProjectID = projectID.Int64
	return rec, nil
}

// ListGrainDisks returns every grain's disk quota state, ordered by id, for
// the periodic measurement pass.
func (tx Tx) ListGrainDisks() ([]GrainDiskRecord, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, diskQuota, diskUsed, diskOverQuota, projectId FROM grains ORDER BY id`)
	if err != nil {
		return nil, exc.WrapError("ListGrainDisks", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []GrainDiskRecord
	for rows.Next() {
		var (
			rec       GrainDiskRecord
			quota     sql.NullString
			projectID sql.NullInt64
		)
		if err := rows.Scan(&rec.ID, &quota, &rec.DiskUsed, &rec.DiskOverQuota, &projectID); err != nil {
			return nil, exc.WrapError("ListGrainDisks", err)
		}
		rec.DiskQuota = quota.String
		rec.ProjectID = projectID.Int64
		ret = append(ret, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("ListGrainDisks", err)
	}
	return ret, nil
}

// SetGrainDiskUsage stores the measured usage and over-quota flag written by
// the size-check pass.
func (tx Tx) SetGrainDiskUsage(grainID types.GrainID, used uint64, overQuota bool) error {
	over := 0
	if overQuota {
		over = 1
	}
	_, err := tx.sqlTx.Exec(
		`UPDATE grains SET diskUsed = ?, diskOverQuota = ? WHERE id = ?`,
		used, over, grainID,
	)
	if err != nil {
		return exc.WrapError("SetGrainDiskUsage", err)
	}
	return nil
}

// GrainDiskUpdate is one grain's measured disk state for a batch write.
type GrainDiskUpdate struct {
	GrainID           types.GrainID
	Used              uint64
	OverQuota         bool
	AllocateProjectID bool
}

// WriteGrainDiskBatch stores one batch of disk-usage measurements in the given
// transaction (M18-02). For an update with AllocateProjectID set, it allocates
// the next free project quota id in the same transaction and returns the ids
// keyed by grain id, so callers need no nested transaction per grain. The
// caller commits; any error rolls the whole batch back.
func (tx Tx) WriteGrainDiskBatch(updates []GrainDiskUpdate) (map[types.GrainID]int64, error) {
	allocated := make(map[types.GrainID]int64)
	for _, u := range updates {
		if err := tx.SetGrainDiskUsage(u.GrainID, u.Used, u.OverQuota); err != nil {
			return nil, err
		}
		if u.AllocateProjectID {
			id, err := tx.AllocateGrainProjectID(u.GrainID)
			if err != nil {
				return nil, err
			}
			allocated[u.GrainID] = id
		}
	}
	return allocated, nil
}

// SetGrainDiskQuota stores a per-grain disk quota override. An empty string
// stores NULL (clears the override, reverting to DISK_QUOTA_BYTES).
func (tx Tx) SetGrainDiskQuota(grainID types.GrainID, quota string) error {
	var q any
	if quota != "" {
		q = quota
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE grains SET diskQuota = ? WHERE id = ?`, q, grainID)
	if err != nil {
		return exc.WrapError("SetGrainDiskQuota", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetGrainDiskQuota", err)
	}
	if n == 0 {
		return ErrNoSuchGrain
	}
	return nil
}

// AllocateGrainProjectID assigns the next free filesystem project quota id to
// a grain and returns it. Project ids are never reused (MAX(projectId)+1, at
// least 1, since 0 is the filesystem default project); a grain that already
// has one keeps it and the existing id is returned.
func (tx Tx) AllocateGrainProjectID(grainID types.GrainID) (int64, error) {
	var current sql.NullInt64
	err := tx.sqlTx.QueryRow(
		`SELECT projectId FROM grains WHERE id = ?`, grainID,
	).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoSuchGrain
	}
	if err != nil {
		return 0, exc.WrapError("AllocateGrainProjectID", err)
	}
	if current.Valid && current.Int64 > 0 {
		return current.Int64, nil
	}
	var maxID sql.NullInt64
	if err := tx.sqlTx.QueryRow(
		`SELECT MAX(projectId) FROM grains`,
	).Scan(&maxID); err != nil {
		return 0, exc.WrapError("AllocateGrainProjectID", err)
	}
	next := int64(1)
	if maxID.Valid && maxID.Int64 >= next {
		next = maxID.Int64 + 1
	}
	if _, err := tx.sqlTx.Exec(
		`UPDATE grains SET projectId = ? WHERE id = ?`, next, grainID,
	); err != nil {
		return 0, exc.WrapError("AllocateGrainProjectID", err)
	}
	return next, nil
}
