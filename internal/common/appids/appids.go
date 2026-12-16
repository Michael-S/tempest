// Package appids resolves Sandstorm's app-ID replacement table.
//
// Sandstorm lets an app recover from a lost or compromised signing key by
// publishing a replacement app ID. Packages signed with the replacement key are
// treated as the same app as the original for listing and updates, while the
// stored package/grain app IDs are left untouched.
//
// The table below is copied verbatim from
// sandstorm_code/src/sandstorm/appid-replacements.capnp (branch dev, HEAD
// 9e77f23f96ae69d138028c62b9456aaba3415e01), const appIdReplacementList. Keep
// it in sync with that file; this is a compatibility exception for repackaged
// apps, not a general rename or fuzzy-matching mechanism.
package appids

import "sort"

// replacement is one original -> replacement app ID pair.
type replacement struct {
	original    string
	replacement string
}

// replacements is the replacement table in Sandstorm's source order.
var replacements = []replacement{
	// Example entry (My Cool Example App by Kenton Varda).
	{
		original:    "vjvekechd398fn1t1kn1dgdnmaekqq9jkjv3zsgzymc4z913ref0",
		replacement: "wq95qmutckc0yfmecv0ky96cqxgp156up8sv81yxvmery58q87jh",
	},
	// Paperwork.
	{
		original:    "vxe8awcxvtj6yu0vgjpm1tsaeu7x8v8tfp71tyvnm6ykkephu9q0",
		replacement: "n8cn71407n4mezn7mg0k5kkm21juuphhecc24hdf9kf56zyxm4ah",
	},
	// draw.io.
	{
		original:    "nfqhx83vvzm80edpgkpax8mhqp176qj2vwg67rgq5e3kjc5r4cyh",
		replacement: "a3w50h1435gsxczugm16q0amwkqm9f4crykzea53sv61pt7phk8h",
	},
	// Wekan.
	{
		original:    "m86q05rdvj14yvn78ghaxynqz7u2svw6rnttptxx49g1785cdv1h",
		replacement: "6jz1aawur7kga7tdsj9kgpxx1yzh6xz1qmrpnqukcp1rekprd9f0",
	},
	// WordPress.
	{
		original:    "aax9j672p6z8n7nyupzvj2nmumeqd4upa0f7mgu8gprwmy53x04h",
		replacement: "zp00qqrha6gp8515ju84ys91syyq8ezv77g9s1r0t3urz92uzmqh",
	},
	// MediaWiki.
	{
		original:    "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70",
		replacement: "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0",
	},
	// Dillinger.
	{
		original:    "fq057t4ek3yt96xsfje6c1wv61pkjkqm9hs1539x4jqxjwzdp7fh",
		replacement: "rh0rw9j3wp3ts3yma3ftea5rnqw9uvmykjesvmwagwtjndr85xe0",
	},
	// MediaGoblin.
	{
		original:    "70awyqss6jq2gkz7dwzsnvumzr07256pzdt3hda9acfuxwh6uh7h",
		replacement: "nx0atsqg5nmhuznkh4e30gu6chyykp0q1eevjq5hvgcwy5wcamgh",
	},
}

func table() map[string]string {
	m := make(map[string]string, len(replacements))
	for _, r := range replacements {
		m[r.original] = r.replacement
	}
	return m
}

// Resolve returns the canonical app ID an app ID resolves to by following
// replacements to a fixed point. Unknown IDs return themselves. A cycle (or
// repeated edge) returns the input app ID rather than looping.
func Resolve(appID string) string {
	return resolveIn(table(), appID)
}

func resolveIn(table map[string]string, appID string) string {
	current := appID
	seen := map[string]bool{current: true}
	for {
		next, ok := table[current]
		if !ok || next == "" {
			return current
		}
		if seen[next] {
			// A cycle: fall back to the caller's input rather than looping
			// or returning an arbitrary member of the cycle.
			return appID
		}
		seen[next] = true
		current = next
	}
}

// Aliases returns appID plus every ID in the replacement table that resolves
// to the same canonical ID, deduplicated and in stable order (the input first,
// then table order). Unknown IDs return a single-element slice containing
// themselves.
func Aliases(appID string) []string {
	return aliasesIn(table(), appID)
}

func aliasesIn(table map[string]string, appID string) []string {
	canonical := resolveIn(table, appID)
	// Collect every ID mentioned in the table (both sides of each edge), sort
	// them, then keep the ones that resolve to the same canonical ID. Sorting
	// makes the order stable and independent of map iteration.
	set := make(map[string]bool, len(table)*2)
	for original, replacement := range table {
		set[original] = true
		if replacement != "" {
			set[replacement] = true
		}
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	ret := []string{appID}
	seen := map[string]bool{appID: true}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		if resolveIn(table, id) == canonical {
			seen[id] = true
			ret = append(ret, id)
		}
	}
	return ret
}
