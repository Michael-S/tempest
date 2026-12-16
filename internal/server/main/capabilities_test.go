package servermain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"math"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

type capabilityFixture struct {
	db    database.DB
	path  string
	srv   *server
	alice types.Credential // owner of grain123 and grain456
	bob   types.Credential // a non-owner user
	admin types.Credential // an admin
}

func newCapabilityFixture(t *testing.T) *capabilityFixture {
	t.Helper()
	db, path := openTestDBFile(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestGrain(t, tx, "grain456", "id_alice")
	alice := addTestCredential(t, tx, "id_alice")
	bob := addTestCredential(t, tx, "id_bob")
	admin := addTestAccountWithCredential(t, tx, "id_root", types.RoleAdmin)
	require.NoError(t, tx.Commit())
	srv, _ := newTestServer(t, db)
	return &capabilityFixture{db: db, path: path, srv: srv, alice: alice, bob: bob, admin: admin}
}

func (f *capabilityFixture) controller(grainID types.GrainID, cred types.Credential) external.UiView_Controller {
	return external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: grainID,
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      f.db,
		Server:  f.srv,
	})
}

type listedOfferedTag struct {
	id             string
	interfaceName  string
	canonicalURL   string
	authentication string
	oauthRequired  bool
	oauthScopes    []string
	unreadable     bool
}

type listedOffered struct {
	quality string
	tags    []listedOfferedTag
}

type listedSaved struct {
	prefix          []byte
	label           string
	kind            string
	created         uint64
	providerGrainID string
	providerRole    string
}

func callListCapabilities(
	t *testing.T,
	ctrl external.UiView_Controller,
) ([]listedOffered, []listedSaved) {
	t.Helper()
	fut, rel := ctrl.ListCapabilities(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	offeredRes, err := res.Offered()
	require.NoError(t, err)
	offered := make([]listedOffered, offeredRes.Len())
	for i := range offered {
		item := offeredRes.At(i)
		quality, err := item.Quality()
		require.NoError(t, err)
		tagsRes, err := item.Tags()
		require.NoError(t, err)
		entry := listedOffered{quality: quality}
		for j := 0; j < tagsRes.Len(); j++ {
			tag := tagsRes.At(j)
			var lt listedOfferedTag
			lt.id, err = tag.Id()
			require.NoError(t, err)
			lt.interfaceName, err = tag.InterfaceName()
			require.NoError(t, err)
			lt.canonicalURL, err = tag.CanonicalUrl()
			require.NoError(t, err)
			lt.authentication, err = tag.Authentication()
			require.NoError(t, err)
			lt.oauthRequired = tag.OauthRequired()
			scopes, err := tag.OauthScopes()
			require.NoError(t, err)
			for k := 0; k < scopes.Len(); k++ {
				s, err := scopes.At(k)
				require.NoError(t, err)
				lt.oauthScopes = append(lt.oauthScopes, s)
			}
			lt.unreadable = tag.Unreadable()
			entry.tags = append(entry.tags, lt)
		}
		offered[i] = entry
	}

	savedRes, err := res.Saved()
	require.NoError(t, err)
	saved := make([]listedSaved, savedRes.Len())
	for i := range saved {
		item := savedRes.At(i)
		prefix, err := item.TokenHashPrefix()
		require.NoError(t, err)
		label, err := item.Label()
		require.NoError(t, err)
		kind, err := item.Kind()
		require.NoError(t, err)
		pg, err := item.ProviderGrainId()
		require.NoError(t, err)
		pr, err := item.ProviderRole()
		require.NoError(t, err)
		saved[i] = listedSaved{
			prefix:          append([]byte(nil), prefix...),
			label:           label,
			kind:            kind,
			created:         item.Created(),
			providerGrainID: pg,
			providerRole:    pr,
		}
	}
	return offered, saved
}

func callRevokeCapability(
	t *testing.T,
	ctrl external.UiView_Controller,
	prefix []byte,
) (bool, string, error) {
	t.Helper()
	fut, rel := ctrl.RevokeCapability(context.Background(),
		func(p external.UiView_Controller_revokeCapability_Params) error {
			return p.SetTokenHashPrefix(prefix)
		})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return false, "", err
	}
	msg, err := res.Message_()
	require.NoError(t, err)
	return res.Ok(), msg, nil
}

func apiSessionPowerboxTag(t *testing.T, seg *capnp.Segment, url, auth string, scopes ...string) capnp.Ptr {
	t.Helper()
	tag, err := apisession.NewApiSession_PowerboxTag(seg)
	require.NoError(t, err)
	require.NoError(t, tag.SetCanonicalUrl(url))
	require.NoError(t, tag.SetAuthentication(auth))
	scopeList, err := tag.NewOauthScopes(int32(len(scopes)))
	require.NoError(t, err)
	for i, s := range scopes {
		require.NoError(t, scopeList.At(i).SetName(s))
	}
	return tag.ToPtr()
}

func capabilityDescriptor(
	t *testing.T,
	quality pb.PowerboxDescriptor_MatchQuality,
	tags []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	},
) pb.PowerboxDescriptor {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	desc, err := pb.NewRootPowerboxDescriptor(seg)
	require.NoError(t, err)
	desc.SetQuality(quality)
	list, err := desc.NewTags(int32(len(tags)))
	require.NoError(t, err)
	for i, spec := range tags {
		list.At(i).SetId(spec.id)
		if spec.value != nil {
			require.NoError(t, list.At(i).SetValue(spec.value(seg)))
		}
	}
	return desc
}

func saveTestCapability(
	t *testing.T,
	db database.DB,
	grainID types.GrainID,
	token []byte,
	label string,
	marker uint64,
) []byte {
	t.Helper()
	tx := beginTestTx(t, db)
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	_, err = tx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     token,
			OwnerType: "grain",
			Owner:     types.AccountID(grainID),
		},
		database.SturdyRefValue{
			Expires:     time.Unix(math.MaxInt64, 0),
			GrainID:     grainID,
			ObjectID:    oid,
			Label:       label,
			SealedToken: []byte("sealed"),
		},
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	sum := sha256.Sum256(token)
	return sum[:8]
}

func TestListCapabilitiesOfferedDecodesDescriptors(t *testing.T) {
	f := newCapabilityFixture(t)

	// Descriptor 1: ApiSession tag with decoded details plus an IpNetwork tag.
	d1 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: apisession.ApiSession_TypeID, value: func(seg *capnp.Segment) capnp.Ptr {
			return apiSessionPowerboxTag(t, seg, "https://api.example", "basic", "read", "write")
		}},
		{id: 0xa982576b7a2a2040},
	})
	// Descriptor 2: unknown tag id carrying an opaque value -> unreadable.
	d2 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: 0x1234, value: func(seg *capnp.Segment) capnp.Ptr {
			txt, err := capnp.NewText(seg, "opaque")
			require.NoError(t, err)
			return txt.ToPtr()
		}},
	})
	// Descriptor 3: acceptable ApiSession tag with a non-struct value -> unreadable.
	d3 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: apisession.ApiSession_TypeID, value: func(seg *capnp.Segment) capnp.Ptr {
			txt, err := capnp.NewText(seg, "not a struct")
			require.NoError(t, err)
			return txt.ToPtr()
		}},
	})
	// Descriptor 4: unacceptable -> omitted from the offered list.
	d4 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: 0xa982576b7a2a2040},
	})

	tx := beginTestTx(t, f.db)
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	reqs, err := viewInfo.NewMatchRequests(4)
	require.NoError(t, err)
	for i, d := range []pb.PowerboxDescriptor{d1, d2, d3, d4} {
		require.NoError(t, capnp.Struct(reqs.At(i)).CopyFrom(capnp.Struct(d)))
	}
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))
	require.NoError(t, tx.Commit())

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	offered, _ := callListCapabilities(t, ctrl)

	require.Len(t, offered, 3, "unacceptable descriptors are omitted")
	first := offered[0]
	assert.Equal(t, "preferred", first.quality)
	require.Len(t, first.tags, 2)
	assert.Equal(t, "ApiSession", first.tags[0].interfaceName)
	assert.Equal(t, "https://api.example", first.tags[0].canonicalURL)
	assert.Equal(t, "basic", first.tags[0].authentication)
	assert.True(t, first.tags[0].oauthRequired)
	assert.Equal(t, []string{"read", "write"}, first.tags[0].oauthScopes)
	assert.False(t, first.tags[0].unreadable)
	assert.Equal(t, "IpNetwork", first.tags[1].interfaceName)
	assert.False(t, first.tags[1].unreadable)

	assert.True(t, offered[1].tags[0].unreadable,
		"an opaque value on an unknown tag is marked unreadable")
	assert.True(t, offered[2].tags[0].unreadable,
		"a non-struct ApiSession value is marked unreadable")

	// A grain whose cache is absent gets an empty offered list, not an error.
	ctrl456 := f.controller("grain456", f.alice)
	defer ctrl456.Release()
	offered, _ = callListCapabilities(t, ctrl456)
	assert.Empty(t, offered, "an absent cache yields an empty offered list")

	// A corrupt cache is also an empty offered list, not an error.
	sqlDB, err := database.OpenSQL(f.path)
	require.NoError(t, err)
	_, err = sqlDB.Exec(`UPDATE grains SET cachedViewInfo = ? WHERE id = ?`,
		[]byte{0xff, 0xff, 0xff, 0xff}, "grain123")
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	offered, _ = callListCapabilities(t, ctrl)
	assert.Empty(t, offered, "an invalid cache yields an empty offered list")
}

func TestListCapabilitiesSavedOmitsToken(t *testing.T) {
	f := newCapabilityFixture(t)

	token := []byte("super-secret-capability-token-1234")
	prefix := saveTestCapability(t, f.db, "grain123", token,
		"address book\nwith a newline", 71)

	// A user's keyring view is not the grain's saved capability and must not
	// appear in the grain's saved list.
	addKeyringView(t, f.db, "id_alice", "grain123", 99)

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	_, saved := callListCapabilities(t, ctrl)
	require.Len(t, saved, 1, "keyring rows are not part of the grain's saved list")
	entry := saved[0]
	assert.Equal(t, prefix, entry.prefix)
	assert.Equal(t, "grainObject", entry.kind)
	assert.Equal(t, "address book with a newline", entry.label,
		"labels are folded to one line")
	assert.Equal(t, "grain123", entry.providerGrainID)
	assert.NotZero(t, entry.created)
	assert.False(t, bytes.Contains(entry.prefix, token),
		"the listing carries only a hash prefix, never the token")
	assert.False(t, strings.Contains(entry.label, string(token)))

	// A long label is capped, and a label with control characters is folded.
	veryLong := strings.Repeat("x", 500)
	prefix2 := saveTestCapability(t, f.db, "grain123", []byte("token-two"), veryLong, 72)
	_, saved = callListCapabilities(t, ctrl)
	require.Len(t, saved, 2)
	for _, s := range saved {
		if bytes.Equal(s.prefix, prefix2) {
			assert.LessOrEqual(t, len(s.label), maxCapabilityLabelLen)
			break
		}
	}
}

func TestRevokeCapabilityRequiresOwnerOrAdmin(t *testing.T) {
	f := newCapabilityFixture(t)
	token := []byte("owned-token")
	prefix := saveTestCapability(t, f.db, "grain123", token, "label", 11)

	bobCtrl := f.controller("grain123", f.bob)
	defer bobCtrl.Release()
	_, _, err := callRevokeCapability(t, bobCtrl, prefix)
	assert.ErrorIs(t, err, ErrNoAccess)

	// The row is still there after the refused attempt.
	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	_, saved := callListCapabilities(t, ctrl)
	require.Len(t, saved, 1)

	ok, _, err := callRevokeCapability(t, ctrl, prefix)
	require.NoError(t, err)
	assert.True(t, ok)

	// An admin may revoke too.
	prefix2 := saveTestCapability(t, f.db, "grain123", []byte("admin-token"), "label2", 12)
	adminCtrl := f.controller("grain123", f.admin)
	defer adminCtrl.Release()
	ok, _, err = callRevokeCapability(t, adminCtrl, prefix2)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestRevokeCapabilityPrefixAmbiguousRejected(t *testing.T) {
	f := newCapabilityFixture(t)

	// Find two tokens whose sha256 shares its first byte, so a one-byte
	// prefix is ambiguous between the two saved rows.
	var tokA, tokB []byte
	seen := map[byte][]byte{}
	for i := 0; i < 2000 && tokB == nil; i++ {
		tok := []byte("ambiguous-token-" + strings.Repeat("a", i%7) + string(rune('A'+i%26)) + time.Now().Format("150405"))
		tok = append(tok, byte(i%256), byte(i/256))
		sum := sha256.Sum256(tok)
		if prev, ok := seen[sum[0]]; ok && !bytes.Equal(prev, tok) {
			tokA, tokB = prev, tok
			break
		}
		seen[sum[0]] = tok
	}
	require.NotNil(t, tokA, "could not find two tokens sharing a hash prefix byte")

	prefixA := saveTestCapability(t, f.db, "grain123", tokA, "A", 21)
	prefixB := saveTestCapability(t, f.db, "grain123", tokB, "B", 22)
	require.Equal(t, prefixA[:1], prefixB[:1])

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	ok, msg, err := callRevokeCapability(t, ctrl, prefixA[:1])
	require.NoError(t, err)
	assert.False(t, ok, "an ambiguous prefix must be refused")
	assert.Contains(t, msg, "ambiguous")

	// Neither row was deleted.
	_, saved := callListCapabilities(t, ctrl)
	assert.Len(t, saved, 2)

	// The full prefix resolves and revokes exactly one.
	ok, _, err = callRevokeCapability(t, ctrl, prefixA)
	require.NoError(t, err)
	assert.True(t, ok)
	_, saved = callListCapabilities(t, ctrl)
	require.Len(t, saved, 1)
	assert.Equal(t, prefixB, saved[0].prefix)
}

func TestRevokeCapabilityDropsWhenLastRefGone(t *testing.T) {
	f := newCapabilityFixture(t)

	// Object 31: the grain saved it and a user has it open in their keyring.
	prefixShared := saveTestCapability(t, f.db, "grain123", []byte("shared-token"), "shared", 31)
	addKeyringView(t, f.db, "id_alice", "grain123", 31)

	// Object 32: only the grain's ref refers to it.
	prefixOwn := saveTestCapability(t, f.db, "grain123", []byte("own-token"), "own", 32)

	view := &fakeMainView{}
	installFakeMainViewForDrop(t, f.srv, "grain123", view)

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()

	ok, _, err := callRevokeCapability(t, ctrl, prefixShared)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Empty(t, view.droppedIDs(),
		"a keyring view still refers to object 31, so MainView.drop must not run")
	assert.Equal(t, 1, countRefs(t, f.db, "grain123", 31),
		"the keyring reference is left in place")

	ok, _, err = callRevokeCapability(t, ctrl, prefixOwn)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []uint64{32}, view.droppedIDs(),
		"removing the last reference tells the app once")
	assert.Equal(t, 0, countRefs(t, f.db, "grain123", 32))
}

func TestRevokeCapabilityWritesAudit(t *testing.T) {
	f := newCapabilityFixture(t)
	token := []byte("audit-secret-token")
	prefix := saveTestCapability(t, f.db, "grain123", token, "my\nlabel", 41)

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	ok, _, err := callRevokeCapability(t, ctrl, prefix)
	require.NoError(t, err)
	assert.True(t, ok)

	tx := beginTestTx(t, f.db)
	entries, err := tx.ListAudit(20)
	require.NoError(t, err)
	var found bool
	for _, e := range entries {
		if e.Action != auditActionCapabilityRevoke {
			continue
		}
		found = true
		assert.Equal(t, types.AccountID("id_alice"), e.Actor)
		assert.Equal(t, "grain123", e.Target)
		assert.Contains(t, e.Detail, "prefix="+hexOf(prefix))
		assert.Contains(t, e.Detail, "label=my label")
		assert.NotContains(t, e.Detail, string(token),
			"the audit detail must never contain the token")
	}
	assert.True(t, found, "revoking a capability must write a capability.revoke audit row")
}

func TestRevokeCapabilityScopedToGrain(t *testing.T) {
	f := newCapabilityFixture(t)

	// grain456 has its own saved capability. grain123's owner asks to revoke
	// that prefix through grain123's controller and must not reach it.
	prefixOther := saveTestCapability(t, f.db, "grain456", []byte("other-grain-token"), "other", 51)

	ctrl := f.controller("grain123", f.alice)
	defer ctrl.Release()
	ok, msg, err := callRevokeCapability(t, ctrl, prefixOther)
	require.NoError(t, err)
	assert.True(t, ok, "a prefix with no matching row in this grain is idempotent success")
	assert.Contains(t, msg, "already gone")

	// The other grain's row is untouched.
	tx := beginTestTx(t, f.db)
	otherSaved, err := tx.GrainSavedCapabilities("grain456")
	require.NoError(t, err)
	require.Len(t, otherSaved, 1)
	assert.Equal(t, prefixOther, otherSaved[0].TokenHashPrefix)
}

// installFakeMainViewForDrop installs view as grainID's running MainView in
// the ContainerSet's views map, which is where revokeCapability looks for the
// app to notify. installFakeContainer only fills the containers map.
func installFakeMainViewForDrop(t *testing.T, srv *server, grainID types.GrainID, view *fakeMainView) {
	t.Helper()
	srv.state.With(func(st *serverState) {
		gm := &grainMainView{}
		gm.set(grain.MainView(grain.MainView_ServerToClient(view)))
		if st.containers.views == nil {
			st.containers.views = make(map[types.GrainID]*grainMainView)
		}
		st.containers.views[grainID] = gm
	})
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&0x0f])
	}
	return string(out)
}
