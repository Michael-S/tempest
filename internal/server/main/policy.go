package servermain

import (
	"fmt"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// OutsideCollaborationError is returned when an organization that disallows
// outside collaboration blocks a share, a link or a redemption. It is typed so
// the UI can render the organization's name, and so tests can distinguish it
// from an ordinary permission error.
//
// LoginRequired is set when the blocked caller is an anonymous guest: the
// message then tells them logging in may give them access (R4), instead of
// implying the link is broken for everyone.
type OutsideCollaborationError struct {
	OrgName       string
	LoginRequired bool
}

func (e *OutsideCollaborationError) Error() string {
	msg := fmt.Sprintf("your organization does not allow sharing outside %s", e.OrgName)
	if e.LoginRequired {
		msg += "; log in to continue"
	}
	return msg
}

// orgPolicy returns the owner's organization when it disallows outside
// collaboration, and nil otherwise (no org, no policy, or an owner who was
// removed from the org and is therefore an ordinary outsider).
func orgPolicy(tx database.Tx, owner types.AccountID) (*database.Org, error) {
	org, err := tx.OrgForAccount(owner)
	if err != nil {
		return nil, err
	}
	if org.ID == "" || !org.DisallowOutsideCollaboration {
		return nil, nil
	}
	return &org, nil
}

// canCollaborate implements R3's CanShareWith/CanRedeemLink/CanCreateGrant
// check: the owner's organization disallows outside collaboration and other is
// not a current member of it. A nil error means the collaboration is allowed.
//
// The authoritative checks are on the server paths - AddGrant, Restore and
// makeSharingToken - because a capability or link can outlive the UI that
// created it.
func canCollaborate(tx database.Tx, owner, other types.AccountID) error {
	org, err := orgPolicy(tx, owner)
	if err != nil || org == nil {
		return err
	}
	member, err := tx.IsOrgMember(org.ID, other)
	if err != nil {
		return err
	}
	if member {
		return nil
	}
	return &OutsideCollaborationError{OrgName: org.Name}
}

// canCreateSharingLink reports whether a new share link may be minted for a
// grain owned by owner. Under an outside-collaboration policy a link is
// refused: a link is a bearer credential whose recipient is unknown when it is
// minted, so there is no way to bound it to members. Links minted before the
// policy was switched on are still checked at redemption (canCollaborate).
func canCreateSharingLink(tx database.Tx, owner types.AccountID) error {
	org, err := orgPolicy(tx, owner)
	if err != nil || org == nil {
		return err
	}
	return &OutsideCollaborationError{OrgName: org.Name}
}
