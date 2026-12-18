package handler

import (
	"testing"

	"github.com/korotovsky/slack-mcp-server/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnitFormatChannelFilter(t *testing.T) {
	// Name differs from the real channel name: name_normalized turns
	// full-width katakana into half-width, which Slack search does not match.
	normalized := "#proj-\uff83\uff7d\uff84"
	cms := &provider.ChannelsCache{
		Channels: map[string]provider.Channel{
			"C0123": {ID: "C0123", Name: normalized},
			"G0456": {ID: "G0456", Name: "#private"},
		},
		ChannelsInv: map[string]string{
			normalized: "C0123",
			"#private": "G0456",
		},
	}

	tests := []struct {
		raw, want string
	}{
		{"C0123", "<#C0123>"},
		{"G0456", "<#G0456>"},
		{normalized, "<#C0123>"},
		{" #private ", "<#G0456>"},
	}
	for _, tc := range tests {
		got, err := formatChannelFilter(cms, tc.raw)
		require.NoError(t, err, tc.raw)
		assert.Equal(t, tc.want, got, tc.raw)
	}

	for _, bad := range []string{"#missing", "C9999", "general"} {
		_, err := formatChannelFilter(cms, bad)
		assert.Error(t, err, bad)
	}
}
