package servermain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"capnproto.org/go/capnp/v3"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	spk "zenhack.net/go/tempest/capnp/package"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Powerbox provider sources (M17-12).
//
// This file builds the picker's choice list per request from state that
// already exists: the caller's keyring and cached GrainViewInfo, the packages
// table (manifest Actions) and on-disk BridgeConfig (powerboxApis). There is no
// persisted registry, no startup cache and no install/update hook: removing,
// updating or uninstalling a package changes the next listing automatically.
//
// A choice is descriptors plus metadata; no capability, capability id or
// descriptor bytes are ever sent to the shell, and nothing is started until the
// user selects a choice.

type powerboxSourceKind string

const (
	pbSourceKeyring       powerboxSourceKind = "keyring"
	pbSourceProviderGrain powerboxSourceKind = "provider-grain"
	pbSourceCreateNew     powerboxSourceKind = "create-new"
	pbSourceManifestAPI   powerboxSourceKind = "manifest-api"
	pbSourceNetwork       powerboxSourceKind = "network"
)

// powerboxChoice is one picker entry.
type powerboxChoice struct {
	Kind        powerboxSourceKind
	ProviderID  string // "grain:<id>", "pkg:<pkgId>:<actionIndex>", "api:<pkgId>:<name>", "network"
	GrainID     string // set for keyring/provider-grain choices
	PackageID   string // set for create-new/manifest-api choices
	ActionIndex uint32
	APIName     string
	Title       string
	ActionLabel string
	Quality     pb.PowerboxDescriptor_MatchQuality
	QueryIndex  int
}

// Quality name used on the wire. Never the numeric enum value: the schema's
// numeric order does not match the preference order.
func qualityName(q pb.PowerboxDescriptor_MatchQuality) string {
	switch q {
	case pb.PowerboxDescriptor_MatchQuality_preferred:
		return "preferred"
	case pb.PowerboxDescriptor_MatchQuality_unacceptable:
		return "unacceptable"
	default:
		if s := q.String(); s != "" {
			return s
		}
		return "acceptable"
	}
}

// powerboxQueryDescriptors decodes the entries of a shell request query. An
// entry that cannot be decoded is a bad query (the existing path reports it).
func powerboxQueryDescriptors(query [][]byte) ([]pb.PowerboxDescriptor, error) {
	out := make([]pb.PowerboxDescriptor, 0, len(query))
	for _, data := range query {
		desc, err := powerbox.DecodeDescriptor(data)
		if err != nil {
			return nil, err
		}
		if !desc.IsValid() {
			return nil, errShellPowerboxBadQuery
		}
		out = append(out, desc)
	}
	return out, nil
}

// bestMatchQuality returns the best quality among a query descriptor list
// against a provision list, plus the query index that produced it. Unacceptable
// matches are reported so the caller can filter them.
func bestMatchQuality(
	query, provisions []pb.PowerboxDescriptor,
) (bool, pb.PowerboxDescriptor_MatchQuality, int) {
	var (
		bestQuality pb.PowerboxDescriptor_MatchQuality
		bestIndex   int
		haveBest    bool
	)
	for qi, q := range query {
		matched, quality := powerbox.MatchDescriptorLists([]pb.PowerboxDescriptor{q}, provisions)
		if !matched {
			continue
		}
		if !haveBest || powerbox.QualityOrder(quality) < powerbox.QualityOrder(bestQuality) {
			bestQuality = quality
			bestIndex = qi
			haveBest = true
		}
	}
	if !haveBest {
		return false, pb.PowerboxDescriptor_MatchQuality_acceptable, 0
	}
	return true, bestQuality, bestIndex
}

// localizedDefaultTextOf returns the default text of a LocalizedText, or "" if
// the pointer is null or unreadable.
func localizedDefaultTextOf(text utilcp.LocalizedText) string {
	if !text.IsValid() {
		return ""
	}
	value, err := text.DefaultText()
	if err != nil {
		return ""
	}
	return value
}

func manifestAppTitle(manifest spk.Manifest) string {
	if !manifest.IsValid() {
		return ""
	}
	title, err := manifest.AppTitle()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(localizedDefaultTextOf(title))
}

func actionLabels(action spk.Manifest_Action, appTitle string) (title, actionLabel string) {
	title = appTitle
	if t, err := action.Title(); err == nil {
		if s := strings.TrimSpace(localizedDefaultTextOf(t)); s != "" {
			actionLabel = s
		}
	}
	if actionLabel == "" {
		noun := "grain"
		if n, err := action.NounPhrase(); err == nil {
			if s := strings.TrimSpace(localizedDefaultTextOf(n)); s != "" {
				noun = s
			}
		}
		actionLabel = "New " + noun
	}
	return title, actionLabel
}

// visiblePackagesForPowerbox returns the packages the account may use, with the
// same visibility predicate as packageAccessibleTo. It uses an account-scoped
// query and never the credential-taking helper (a read path must not be able
// to create an account).
func (s *server) visiblePackagesForPowerbox(
	tx database.Tx, accountID types.AccountID, role types.Role,
) ([]database.Package, error) {
	var (
		pkgs []database.Package
		err  error
	)
	if role.Encompasses(types.RoleAdmin) {
		all, allErr := tx.AllPackages()
		if allErr != nil {
			return nil, allErr
		}
		pkgs = make([]database.Package, 0, len(all))
		for _, p := range all {
			pkgs = append(pkgs, p.Package)
		}
	} else {
		pkgs, err = tx.AccountPackages(accountID)
		if err != nil {
			return nil, err
		}
	}
	out := make([]database.Package, 0, len(pkgs))
	for _, pkg := range pkgs {
		if packageAccessibleTo(role, accountID, pkg) {
			out = append(out, pkg)
		}
	}
	return out, nil
}

// readBridgeConfigOnDemand reads a package's BridgeConfig from the
// `sandstorm-http-bridge-config` file in its installed package directory. It
// returns nil when the package has no bridge config or the file is missing or
// malformed: provider metadata is optional and must never fail a shell listing.
func (s *server) readBridgeConfigOnDemand(pkgID types.ID[database.Package]) spk.BridgeConfig {
	path := filepath.Join(s.packagesDir(), string(pkgID), "sandstorm-http-bridge-config")
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 8<<20 {
		return spk.BridgeConfig{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return spk.BridgeConfig{}
	}
	msg, err := capnp.Unmarshal(data)
	if err != nil {
		s.log.Debug("powerbox: ignoring unreadable bridge config", "package", string(pkgID), "error", err)
		return spk.BridgeConfig{}
	}
	cfg, err := spk.ReadRootBridgeConfig(msg)
	if err != nil {
		s.log.Debug("powerbox: ignoring unreadable bridge config", "package", string(pkgID), "error", err)
		return spk.BridgeConfig{}
	}
	if !cfg.IsValid() {
		return spk.BridgeConfig{}
	}
	return cfg
}

// manifestAPIProvisionDescriptor builds the provision descriptor for a
// manifest PowerboxApi: one tag whose id is ApiSession's interface id and whose
// value is the API's PowerboxTag struct (canonicalUrl/oauthScopes/authentication
// participate through the normal tag matcher).
func manifestAPIProvisionDescriptor(tag apisession.ApiSession_PowerboxTag) (pb.PowerboxDescriptor, bool) {
	if !capnp.Struct(tag).IsValid() {
		return pb.PowerboxDescriptor{}, false
	}
	_, seg := capnp.NewSingleSegmentMessage(nil)
	desc, err := pb.NewRootPowerboxDescriptor(seg)
	if err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
	if err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	value, err := capnp.NewStruct(seg, capnp.Struct(tag).Size())
	if err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	if err := value.CopyFrom(capnp.Struct(tag)); err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	tags.At(0).SetId(apisession.ApiSession_TypeID)
	if err := tags.At(0).SetValue(value.ToPtr()); err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	if err := desc.SetTags(tags); err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	return desc, true
}

// powerboxChoices builds the picker's choices for one account and query.
//
// When offer is nil this is a request interaction: keyring grains advertising
// matchRequests (provider-grain), create-new actions with input.none,
// manifest PowerboxApi exports, and the platform IpNetwork source. When offer
// is non-nil this is an offer interaction: keyring grains advertising
// matchOffers and create-new actions with input.capability matched against the
// offered descriptor. Identity, email and web-publishing providers are
// deliberately omitted (no source exists for them; documented in
// doc/powerbox.md).
//
// Choices are sorted by quality order, then title, then provider id, and
// unacceptable matches are dropped.
func (s *server) powerboxChoices(
	ctx context.Context,
	tx database.Tx,
	accountID types.AccountID,
	role types.Role,
	query [][]byte,
	offer *pb.PowerboxDescriptor,
) ([]powerboxChoice, error) {
	var queryDescs []pb.PowerboxDescriptor
	if offer != nil {
		if !offer.IsValid() {
			return nil, errShellPowerboxBadQuery
		}
		queryDescs = []pb.PowerboxDescriptor{*offer}
	} else {
		var err error
		queryDescs, err = powerboxQueryDescriptors(query)
		if err != nil {
			return nil, err
		}
	}
	if len(queryDescs) == 0 {
		return nil, nil
	}

	var choices []powerboxChoice

	if offer == nil {
		// Platform network source, unchanged: one candidate is enough even if
		// several query entries ask for it.
		for qi, desc := range queryDescs {
			if powerbox.WantsIpNetwork(desc) {
				choices = append(choices, powerboxChoice{
					Kind:       pbSourceNetwork,
					ProviderID: "network",
					Quality:    desc.Quality(),
					QueryIndex: qi,
				})
				break
			}
		}
	}

	// Keyring grains: matchRequests for requests, matchOffers for offers. The
	// grain must be in the caller's keyring and its cached ViewInfo present;
	// nothing is started here.
	views, err := tx.AccountKeyring(accountID).AllUiViews()
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		viewInfo, ok, err := tx.GrainViewInfo(view.Grain.ID)
		if err != nil {
			return nil, err
		}
		if !ok || !viewInfo.IsValid() {
			continue
		}
		var (
			raw        pb.PowerboxDescriptor_List
			matchErr   error
			provisions []pb.PowerboxDescriptor
		)
		if offer == nil {
			raw, matchErr = viewInfo.MatchRequests()
		} else {
			raw, matchErr = viewInfo.MatchOffers()
		}
		if matchErr != nil || !raw.IsValid() || raw.Len() == 0 {
			continue
		}
		for i := 0; i < raw.Len(); i++ {
			if raw.At(i).IsValid() {
				provisions = append(provisions, raw.At(i))
			}
		}
		matched, quality, qi := bestMatchQuality(queryDescs, provisions)
		if !matched || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
			continue
		}
		choices = append(choices, powerboxChoice{
			Kind:       pbSourceProviderGrain,
			ProviderID: "grain:" + string(view.Grain.ID),
			GrainID:    string(view.Grain.ID),
			Title:      view.Grain.Title,
			Quality:    quality,
			QueryIndex: qi,
		})
	}

	// Package metadata: create-new actions and manifest PowerboxApi exports.
	pkgs, err := s.visiblePackagesForPowerbox(tx, accountID, role)
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		appTitle := manifestAppTitle(pkg.Manifest)
		if appTitle == "" {
			appTitle = string(pkg.ID)
		}
		if pkg.Manifest.IsValid() {
			actions, actionErr := pkg.Manifest.Actions()
			if actionErr != nil {
				s.log.Debug("powerbox: skipping unreadable actions", "package", string(pkg.ID), "error", actionErr)
			} else {
				for i := 0; i < actions.Len(); i++ {
					action := actions.At(i)
					labelTitle, actionLabel := actionLabels(action, appTitle)
					input := action.Input()
					if !input.IsValid() {
						s.log.Debug("powerbox: skipping action with null input",
							"package", string(pkg.ID), "action", i)
						continue
					}
					switch input.Which() {
					case spk.Manifest_Action_input_Which_none:
						if offer != nil {
							continue
						}
						// A create-new action with no input can satisfy any
						// request: it makes a new grain rather than wrapping an
						// existing capability.
						quality := queryDescs[0].Quality()
						choices = append(choices, powerboxChoice{
							Kind:        pbSourceCreateNew,
							ProviderID:  fmt.Sprintf("pkg:%s:%d", pkg.ID, i),
							PackageID:   string(pkg.ID),
							ActionIndex: uint32(i),
							Title:       labelTitle,
							ActionLabel: actionLabel,
							Quality:     quality,
							QueryIndex:  0,
						})
					case spk.Manifest_Action_input_Which_capability:
						if offer == nil {
							continue
						}
						descs, descErr := input.Capability()
						if descErr != nil {
							s.log.Debug("powerbox: skipping unreadable action capability input",
								"package", string(pkg.ID), "action", i, "error", descErr)
							continue
						}
						provisions := make([]pb.PowerboxDescriptor, 0, descs.Len())
						for j := 0; j < descs.Len(); j++ {
							if descs.At(j).IsValid() {
								provisions = append(provisions, descs.At(j))
							}
						}
						matched, quality, qi := bestMatchQuality(queryDescs, provisions)
						if !matched || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
							continue
						}
						choices = append(choices, powerboxChoice{
							Kind:        pbSourceCreateNew,
							ProviderID:  fmt.Sprintf("pkg:%s:%d", pkg.ID, i),
							PackageID:   string(pkg.ID),
							ActionIndex: uint32(i),
							Title:       labelTitle,
							ActionLabel: actionLabel,
							Quality:     quality,
							QueryIndex:  qi,
						})
					default:
						s.log.Debug("powerbox: skipping action with unknown input variant",
							"package", string(pkg.ID), "action", i)
					}
				}
			}
		}
		if offer != nil {
			continue
		}
		cfg := s.readBridgeConfigOnDemand(pkg.ID)
		if !cfg.IsValid() {
			continue
		}
		apis, apiErr := cfg.PowerboxApis()
		if apiErr != nil {
			s.log.Debug("powerbox: skipping unreadable powerboxApis",
				"package", string(pkg.ID), "error", apiErr)
			continue
		}
		for i := 0; i < apis.Len(); i++ {
			api := apis.At(i)
			name, nameErr := api.Name()
			if nameErr != nil || name == "" {
				s.log.Debug("powerbox: skipping manifest API with empty name",
					"package", string(pkg.ID), "api", i)
				continue
			}
			tag, tagErr := api.Tag()
			if tagErr != nil {
				s.log.Debug("powerbox: skipping manifest API with unreadable tag",
					"package", string(pkg.ID), "api", name, "error", tagErr)
				continue
			}
			provisionDesc, ok := manifestAPIProvisionDescriptor(tag)
			if !ok {
				s.log.Debug("powerbox: skipping manifest API with invalid tag",
					"package", string(pkg.ID), "api", name)
				continue
			}
			matched, quality, qi := bestMatchQuality(queryDescs, []pb.PowerboxDescriptor{provisionDesc})
			if !matched || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
				continue
			}
			label := appTitle
			display, displayErr := api.DisplayInfo()
			if displayErr == nil && display.IsValid() {
				if t, titleErr := display.Title(); titleErr == nil {
					if s := strings.TrimSpace(localizedDefaultTextOf(t)); s != "" {
						label = s
					}
				}
			}
			choices = append(choices, powerboxChoice{
				Kind:       pbSourceManifestAPI,
				ProviderID: fmt.Sprintf("api:%s:%s", pkg.ID, name),
				PackageID:  string(pkg.ID),
				APIName:    name,
				Title:      label,
				Quality:    quality,
				QueryIndex: qi,
			})
		}
	}

	sort.SliceStable(choices, func(i, j int) bool {
		qi, qj := powerbox.QualityOrder(choices[i].Quality), powerbox.QualityOrder(choices[j].Quality)
		if qi != qj {
			return qi < qj
		}
		if choices[i].Title != choices[j].Title {
			return choices[i].Title < choices[j].Title
		}
		return choices[i].ProviderID < choices[j].ProviderID
	})
	return choices, nil
}
