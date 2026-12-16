package appids

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const (
	mediaWikiOld   = "p04q48xd2kgkystkrda5n77kdns6u569wnactgh904tf7s3vev70"
	mediaWikiNew   = "yzsw82ka30zwtv4xvq6pkm71zdz19rwx7dgm5qvm5hvjudq8g0a0"
	dillingerOld   = "fq057t4ek3yt96xsfje6c1wv61pkjkqm9hs1539x4jqxjwzdp7fh"
	dillingerNew   = "rh0rw9j3wp3ts3yma3ftea5rnqw9uvmykjesvmwagwtjndr85xe0"
	mediaGoblinOld = "70awyqss6jq2gkz7dwzsnvumzr07256pzdt3hda9acfuxwh6uh7h"
	mediaGoblinNew = "nx0atsqg5nmhuznkh4e30gu6chyykp0q1eevjq5hvgcwy5wcamgh"
)

func TestResolveAppID(t *testing.T) {
	cases := []struct {
		name  string
		table map[string]string
		in    string
		want  string
	}{
		{"direct replacement", nil, mediaWikiOld, mediaWikiNew},
		{"replacement is fixed point", nil, mediaWikiNew, mediaWikiNew},
		{"dillinger", nil, dillingerOld, dillingerNew},
		{"mediagoblin", nil, mediaGoblinOld, mediaGoblinNew},
		{"unknown", nil, "unknown-app-id", "unknown-app-id"},
		{"empty", nil, "", ""},
		{
			"chain",
			map[string]string{"a": "b", "b": "c"},
			"a",
			"c",
		},
		{
			"direct cycle returns input",
			map[string]string{"a": "b", "b": "a"},
			"a",
			"a",
		},
		{
			"cycle after chain returns input",
			map[string]string{"a": "b", "b": "c", "c": "b"},
			"a",
			"a",
		},
		{
			"self loop returns input",
			map[string]string{"a": "a"},
			"a",
			"a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.table == nil {
				assert.Equal(t, tc.want, Resolve(tc.in))
			} else {
				assert.Equal(t, tc.want, resolveIn(tc.table, tc.in))
			}
		})
	}
}

func TestAliases(t *testing.T) {
	assert.Equal(t, []string{mediaWikiOld, mediaWikiNew}, Aliases(mediaWikiOld))
	assert.Equal(t, []string{mediaWikiNew, mediaWikiOld}, Aliases(mediaWikiNew))
	assert.Equal(t, []string{dillingerOld, dillingerNew}, Aliases(dillingerOld))
	assert.Equal(t, []string{mediaGoblinOld, mediaGoblinNew}, Aliases(mediaGoblinOld))
	assert.Equal(t, []string{"unknown-app-id"}, Aliases("unknown-app-id"))
	assert.Equal(t, []string{""}, Aliases(""))

	// Chains: every ID that resolves to the same fixed point is an alias.
	table := map[string]string{"a": "b", "b": "c"}
	assert.Equal(t, []string{"a", "b", "c"}, aliasesIn(table, "a"))
	assert.Equal(t, []string{"b", "a", "c"}, aliasesIn(table, "b"))
	assert.Equal(t, []string{"c", "a", "b"}, aliasesIn(table, "c"))
}
