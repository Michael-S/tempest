package servermain

import (
	"log/slog"
	"time"

	"capnproto.org/go/capnp/v3"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/capnp/identity"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	// activityRecipientCap bounds how many rows one event fans out to. A
	// busy grain can mention a whole contact list; the cap keeps one call
	// from writing an unbounded number of rows. Truncation is logged.
	activityRecipientCap = 100

	// activityRetention is how long a feed row is kept before the purge
	// loop deletes it (M4-06a R6).
	activityRetention = 90 * 24 * time.Hour
)

// recordActivity writes one row per recipient of ev. It is the whole server
// side of SessionContext.activity and SandstormApi.backgroundActivity:
//
//   - The recipient set is the explicit users the app marked as mentioned or
//     subscribed. With `onlyOwner` (backgroundActivity) it is just the grain
//     owner, because there is no acting user to attribute the event to.
//   - For a normal event, the grain owner is added when the app's
//     ActivityTypeDef sets notifySubscribers or autoSubscribeToGrain, which is
//     the only subscription state release 1 has.
//   - `canView` is the app's claim, never trusted alone: every non-owner
//     recipient is re-checked against the real grant model, so a revoked user
//     gets no row and the event's existence does not leak (R2, Pitfalls).
//   - The actor is the account whose SessionContext posted the event
//     (activity.capnp), and is stored so the email digest can name them
//     (M4-06b R1). It is empty for backgroundActivity.
//
// The returned ids are the recipients the app explicitly mentioned, minus the
// actor: those are the ones eligible for the email digest (M4-06b). The caller
// commits the transaction, then hands them to notifier.enqueue.
//
// The call runs in the caller's transaction; the caller commits.
func recordActivity(
	tx database.Tx,
	log *slog.Logger,
	grainID types.GrainID,
	owner types.AccountID,
	actor types.AccountID,
	ev activity.ActivityEvent,
	onlyOwner bool,
) ([]types.AccountID, error) {
	typeDef, hasType := activityTypeDef(tx, grainID, ev.Type())
	title := activityTitle(ev, typeDef, hasType)

	type recipient struct {
		id        types.AccountID
		mentioned bool
	}
	var recipients []recipient
	if onlyOwner {
		recipients = []recipient{{id: owner}}
	} else {
		seen := make(map[types.AccountID]bool, 4)
		add := func(id types.AccountID, mentioned bool) {
			if id == "" || seen[id] {
				return
			}
			seen[id] = true
			recipients = append(recipients, recipient{id: id, mentioned: mentioned})
		}

		users, err := ev.Users()
		if err != nil {
			return nil, err
		}
		for i := 0; i < users.Len(); i++ {
			u := users.At(i)
			// A listed identity with neither flag says nothing about the
			// user's relationship to the event (activity.capnp), so it is
			// not a reason to notify them.
			if !u.Mentioned() && !u.Subscribed() {
				continue
			}
			if acct, ok := accountIDForIdentity(u.Identity()); ok {
				add(acct, u.Mentioned())
			}
		}
		if hasType && (typeDef.NotifySubscribers() || typeDef.AutoSubscribeToGrain()) {
			add(owner, false)
		}
	}

	if len(recipients) > activityRecipientCap {
		if log != nil {
			log.Warn("activity fan-out truncated",
				"grain", grainID,
				"recipients", len(recipients),
				"cap", activityRecipientCap)
		}
		recipients = recipients[:activityRecipientCap]
	}

	path, err := ev.Path()
	if err != nil {
		return nil, err
	}
	var threadPath string
	if ev.HasThread() {
		thread, err := ev.Thread()
		if err != nil {
			return nil, err
		}
		threadPath, err = thread.Path()
		if err != nil {
			return nil, err
		}
	}

	now := time.Now()
	var mentionable []types.AccountID
	for _, r := range recipients {
		if r.id != owner {
			// lookupPermissions returns ErrNoAccess when the account holds
			// nothing on the grain. Any database error skips the recipient
			// too: a fan-out failure must not notify on a guess.
			if _, _, err := lookupPermissions(tx, r.id, grainID); err != nil {
				continue
			}
		}
		err := tx.InsertActivity(database.NewActivity{
			GrainID:    grainID,
			AccountID:  r.id,
			ActorID:    actor,
			Path:       path,
			ThreadPath: threadPath,
			TypeID:     ev.Type(),
			Title:      title,
			Mentioned:  r.mentioned,
			CreatedAt:  now,
		})
		if err != nil {
			return nil, err
		}
		// Nobody wants an email about their own action, even when an app
		// mentions the actor in the event they posted.
		if r.mentioned && r.id != actor {
			mentionable = append(mentionable, r.id)
		}
	}
	return mentionable, nil
}

// accountIDForIdentity maps an Identity capability back to its account. It
// only resolves identities minted by this server (identityImpl); an identity
// from another server, a proxy, or a foreign implementation is not guessable
// and is skipped, exactly as SandstormApi.getIdentityId treats one. An
// identity handed to a session that has since ended is refused as well
// (M17-15 R4).
//
// Apps receive the acting user's Identity in UserInfo.identity (M17-15), so a
// mention of that identity resolves here; the actor and grain owner paths do
// not depend on it.
func accountIDForIdentity(id identity.Identity) (types.AccountID, bool) {
	if !capnp.Client(id).IsValid() {
		return "", false
	}
	snapshot := capnp.Client(id).Snapshot()
	defer snapshot.Release()
	srv, ok := cpserver.IsServer(snapshot.Brand())
	if !ok {
		return "", false
	}
	impl, ok := srv.(identityImpl)
	if !ok || impl.session.isRevoked() {
		return "", false
	}
	return impl.accountID, true
}

// activityTypeDef looks up the ActivityTypeDef for typeID from the grain's
// cached UiView.ViewInfo. The app hands the platform its type definitions
// there (grain.capnp:ViewInfo.eventTypes), which is the delivery path the
// step asks about; ok is false when the grain has never started (no cached
// ViewInfo) or the app has fewer types than typeID, and callers then fall back
// to the generic title and no subscription flags.
//
// The returned struct points into the decoded ViewInfo message, which stays
// alive as long as the value does.
func activityTypeDef(tx database.Tx, grainID types.GrainID, typeID uint16) (activity.ActivityTypeDef, bool) {
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil || !ok {
		return activity.ActivityTypeDef{}, false
	}
	types_, err := viewInfo.EventTypes()
	if err != nil || int(typeID) >= types_.Len() {
		return activity.ActivityTypeDef{}, false
	}
	return types_.At(int(typeID)), true
}

// activityTitle derives the row title ActivityEvent cannot supply: the
// notification caption first, then the thread title, then the app's verb
// phrase for the event type, and finally a generic label.
func activityTitle(ev activity.ActivityEvent, typeDef activity.ActivityTypeDef, hasType bool) string {
	if ev.HasNotification() {
		if notification, err := ev.Notification(); err == nil {
			if caption, err := notification.Caption(); err == nil {
				if text := localizedDefault(caption); text != "" {
					return text
				}
			}
		}
	}
	if ev.HasThread() {
		if thread, err := ev.Thread(); err == nil {
			if title, err := thread.Title(); err == nil {
				if text := localizedDefault(title); text != "" {
					return text
				}
			}
		}
	}
	if hasType {
		if verb, err := typeDef.VerbPhrase(); err == nil {
			if text := localizedDefault(verb); text != "" {
				return text
			}
		}
	}
	return "Activity"
}

// localizedDefault unwraps a LocalizedText to its default string. The platform
// itself has no locale preference for these short labels, and a null
// LocalizedText (the common case for an optional field) is an empty string.
func localizedDefault(text utilcp.LocalizedText) string {
	if !text.IsValid() {
		return ""
	}
	s, err := text.DefaultText()
	if err != nil {
		return ""
	}
	return s
}
