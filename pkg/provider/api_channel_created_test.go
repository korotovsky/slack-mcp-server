package provider

import (
	"encoding/json"
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitMapChannelFromSlackPreservesCreated(t *testing.T) {
	c := slack.Channel{}
	c.ID = "G123"
	c.Name = "mpdm-a--b-1"
	c.NameNormalized = "mpdm-a--b-1"
	c.IsMpIM = true
	c.Created = slack.JSONTime(1700000000)

	ch := MapChannelFromSlack(c, map[string]slack.User{})
	assert.Equal(t, int64(1700000000), ch.Created)
}

func TestUnitChannelCacheCreatedBackwardsCompatible(t *testing.T) {
	var old []Channel
	require.NoError(t, json.Unmarshal([]byte(`[{"id":"C1","name":"#general","memberCount":3}]`), &old))
	require.Len(t, old, 1)
	assert.Equal(t, int64(0), old[0].Created)

	data, err := json.Marshal(Channel{ID: "C1"})
	require.NoError(t, err)
	assert.NotContains(t, string(data), "created", "zero Created is omitted")

	data, err = json.Marshal(Channel{ID: "C2", Created: 42})
	require.NoError(t, err)
	var round Channel
	require.NoError(t, json.Unmarshal(data, &round))
	assert.Equal(t, int64(42), round.Created)
}
