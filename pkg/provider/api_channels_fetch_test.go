package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

type convResp struct {
	channels []slack.Channel
	cursor   string
	err      error
}

// mockConvClient serves scripted GetConversationsContext responses in order.
type mockConvClient struct {
	SlackAPI

	responses []convResp
	cursors   []string // cursor seen on each call
	calls     int
}

func (m *mockConvClient) GetConversationsContext(_ context.Context, p *slack.GetConversationsParameters) ([]slack.Channel, string, error) {
	m.cursors = append(m.cursors, p.Cursor)
	// Once the script is exhausted the last response repeats.
	r := m.responses[min(m.calls, len(m.responses)-1)]
	m.calls++
	return r.channels, r.cursor, r.err
}

func newConvChannel(id, name string, private bool) slack.Channel {
	c := slack.Channel{}
	c.ID = id
	c.Name = name
	c.IsPrivate = private
	return c
}

func newChannelsTestProvider(t *testing.T, client SlackAPI) (*ApiProvider, *[]time.Duration) {
	t.Helper()
	var sleeps []time.Duration
	ap := &ApiProvider{
		client:            client,
		logger:            zap.NewNop(),
		rateLimiter:       rate.NewLimiter(rate.Inf, 1),
		channelsCachePath: filepath.Join(t.TempDir(), "channels_cache.json"),
		sleepFn: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return ctx.Err()
		},
	}
	ap.usersSnapshot.Store(&UsersCache{Users: map[string]slack.User{}, UsersInv: map[string]string{}})
	return ap, &sleeps
}

func TestUnitFetchChannelsRetriesOn429(t *testing.T) {
	client := &mockConvClient{responses: []convResp{
		{channels: []slack.Channel{newConvChannel("C1", "pub", false)}, cursor: "p2"},
		{err: &slack.RateLimitedError{RetryAfter: 3 * time.Millisecond}},
		{err: &slack.RateLimitedError{RetryAfter: 0}}, // defaults to 1s (sleep is injected)
		{channels: []slack.Channel{newConvChannel("G1", "priv", true)}},
	}}
	ap, sleeps := newChannelsTestProvider(t, client)

	require.NoError(t, ap.fetchAndStoreChannels(context.Background()))

	assert.Equal(t, []time.Duration{3 * time.Millisecond, defaultRetryAfter}, *sleeps)
	assert.Equal(t, []string{"", "p2", "p2", "p2"}, client.cursors, "429 retries the same page")

	snap := ap.channelsSnapshot.Load()
	require.NotNil(t, snap)
	assert.Len(t, snap.Channels, 2)
	assert.Contains(t, snap.Channels, "C1")
	assert.Contains(t, snap.Channels, "G1")
	assert.True(t, ap.channelsReady.Load())

	data, err := os.ReadFile(ap.channelsCachePath)
	require.NoError(t, err)
	var cached []Channel
	require.NoError(t, json.Unmarshal(data, &cached))
	assert.Len(t, cached, 2)
}

func TestUnitFetchChannelsFailurePreservesCache(t *testing.T) {
	existing := &ChannelsCache{
		Channels:    map[string]Channel{"OLD1": {ID: "OLD1", Name: "old-a"}, "OLD2": {ID: "OLD2", Name: "old-b", IsPrivate: true}},
		ChannelsInv: map[string]string{"old-a": "OLD1", "old-b": "OLD2"},
	}
	const oldFile = `[{"id":"OLD1","name":"old-a"},{"id":"OLD2","name":"old-b","private":true}]`

	page1 := convResp{channels: []slack.Channel{newConvChannel("C1", "pub", false)}, cursor: "p2"}
	exhausted := []convResp{page1}
	for i := 0; i <= maxRateLimitRetries; i++ {
		exhausted = append(exhausted, convResp{err: &slack.RateLimitedError{RetryAfter: time.Millisecond}})
	}

	tests := []struct {
		name      string
		responses []convResp
		wantErr   func(error) bool
		wantCalls int
	}{
		{
			name:      "non-retryable error",
			responses: []convResp{page1, {err: errors.New("boom")}},
			wantErr:   func(err error) bool { return err != nil && err.Error() == "boom" },
			wantCalls: 2,
		},
		{
			name:      "429 retries exhausted",
			responses: exhausted,
			wantErr: func(err error) bool {
				var rl *slack.RateLimitedError
				return errors.As(err, &rl)
			},
			wantCalls: 1 + maxRateLimitRetries + 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &mockConvClient{responses: tt.responses}
			ap, _ := newChannelsTestProvider(t, client)
			ap.channelsSnapshot.Store(existing)
			ap.channelsReady.Store(true)
			require.NoError(t, os.WriteFile(ap.channelsCachePath, []byte(oldFile), 0600))

			err := ap.fetchAndStoreChannels(context.Background())
			require.Error(t, err)
			assert.True(t, tt.wantErr(err), "unexpected error: %v", err)
			assert.Equal(t, tt.wantCalls, client.calls)
			client.calls = len(client.responses) // keep replaying the final failure

			assert.Same(t, existing, ap.channelsSnapshot.Load(), "snapshot must not be replaced")
			data, rerr := os.ReadFile(ap.channelsCachePath)
			require.NoError(t, rerr)
			assert.Equal(t, oldFile, string(data), "cache file must not be modified")

			// GetChannels (no error return) must also keep the snapshot.
			got := ap.GetChannels(context.Background(), AllChanTypes)
			assert.Len(t, got, 2)
			assert.Same(t, existing, ap.channelsSnapshot.Load())
		})
	}
}

func TestUnitFetchChannelsContextCanceledWhileWaiting(t *testing.T) {
	client := &mockConvClient{responses: []convResp{
		{err: &slack.RateLimitedError{RetryAfter: time.Hour}},
	}}
	ap, _ := newChannelsTestProvider(t, client)
	ap.sleepFn = nil // use the real timer; ctx cancellation must interrupt it

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := ap.getChannelsMultiType(ctx, AllChanTypes)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Equal(t, 1, client.calls)
}
