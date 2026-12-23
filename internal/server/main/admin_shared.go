package servermain

import (
	"errors"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// accountDisplayNameOrID returns the account's display name, falling back to
// its id when the profile has no name. A missing account is not an error: the
// id is still shown. Other database errors are returned to the caller.
func accountDisplayNameOrID(tx database.Tx, id types.AccountID) (string, error) {
	name := string(id)
	account, err := tx.AccountByID(id)
	if err == nil && account.DisplayName != "" {
		name = account.DisplayName
	} else if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
		return "", err
	}
	return name, nil
}

// loadGrainRowsWithOwners lists every grain with its limits and resolves each
// owner's display name in the same transaction. It is shared by the admin
// grains and resources pages.
func loadGrainRowsWithOwners(tx database.Tx) ([]database.AdminGrainRow, map[types.AccountID]string, error) {
	rows, err := tx.ListGrainsWithLimits()
	if err != nil {
		return nil, nil, err
	}
	ownerNames := make(map[types.AccountID]string)
	for _, row := range rows {
		if _, done := ownerNames[row.Owner]; done {
			continue
		}
		name, err := accountDisplayNameOrID(tx, row.Owner)
		if err != nil {
			return nil, nil, err
		}
		ownerNames[row.Owner] = name
	}
	return rows, ownerNames, nil
}

// grainSampleSummary is the display-ready memory summary shared by the admin
// resources overview and the per-grain breakdown page.
type grainSampleSummary struct {
	Final          bool
	CurrentBytes   uint64
	PeakBytes      uint64
	Limit          string
	LimitUnlimited bool
	Anon           string
	File           string
	EventsMax      uint64
	EventsOOMKill  uint64
	SampleCount    int
	LastSample     string
}

// summarizeGrainHistory derives the latest sample and the history peak from a
// grain's samples. An empty history returns the zero summary.
func summarizeGrainHistory(hist []GrainSample) grainSampleSummary {
	if len(hist) == 0 {
		return grainSampleSummary{}
	}
	latest := hist[len(hist)-1]
	var peak uint64
	for _, sample := range hist {
		if sample.Usage.MemoryPeak > peak {
			peak = sample.Usage.MemoryPeak
		}
	}
	return grainSampleSummary{
		Final:          latest.Final,
		CurrentBytes:   latest.Usage.MemoryCurrent,
		PeakBytes:      peak,
		Limit:          formatByteCount(latest.Usage.MemoryMax),
		LimitUnlimited: latest.Usage.MemoryMax == 0,
		Anon:           formatByteCount(latest.Usage.MemoryAnon),
		File:           formatByteCount(latest.Usage.MemoryFile),
		EventsMax:      latest.Usage.MemoryEventsMax,
		EventsOOMKill:  latest.Usage.MemoryEventsOOMKill,
		SampleCount:    len(hist),
		LastSample:     latest.At.UTC().Format(time.RFC3339),
	}
}
