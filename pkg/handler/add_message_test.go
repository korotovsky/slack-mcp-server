package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/korotovsky/slack-mcp-server/pkg/provider"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// postedBlocks calls conversations_add_message against a fake Slack API and
// returns the blocks JSON that reached chat.postMessage.
func postedBlocks(t *testing.T, args map[string]any) string {
	t.Helper()

	var blocks string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth.test", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"ok":true,"url":"https://test.slack.com/","team_id":"T1","user_id":"U1"}`)
	})
	mux.HandleFunc("/api/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		blocks = r.FormValue("blocks")
		fmt.Fprint(w, `{"ok":true,"channel":"C1","ts":"1.1"}`)
	})
	slackAPI := httptest.NewTLSServer(mux)
	t.Cleanup(slackAPI.Close)

	// The Slack API host is hardcoded, so a proxy tunnels every request to the fake.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		client, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer client.Close()
		upstream, err := net.Dial("tcp", slackAPI.Listener.Addr().String())
		if err != nil {
			t.Errorf("dial fake Slack API: %v", err)
			return
		}
		defer upstream.Close()
		fmt.Fprint(client, "HTTP/1.1 200 OK\r\n\r\n")
		go io.Copy(upstream, client)
		io.Copy(client, upstream)
	}))
	t.Cleanup(proxy.Close)

	for key, value := range map[string]string{
		"SLACK_MCP_XOXP_TOKEN":         "xoxp-test",
		"SLACK_MCP_PROXY":              proxy.URL,
		"SLACK_MCP_SERVER_CA_INSECURE": "true",
		"SLACK_MCP_SERVER_CA":          "",
		"SLACK_MCP_CUSTOM_TLS":         "",
		"SLACK_MCP_USERS_CACHE":        filepath.Join(t.TempDir(), "users.json"),
		"SLACK_MCP_CHANNELS_CACHE":     filepath.Join(t.TempDir(), "channels.json"),
		"SLACK_MCP_ADD_MESSAGE_TOOL":   "true",
		"SLACK_MCP_ADD_MESSAGE_MARK":   "",
	} {
		t.Setenv(key, value)
	}

	logger := zaptest.NewLogger(t)
	apiProvider := provider.New("stdio", logger)
	apiProvider.SkipCache()
	handler := &ConversationsHandler{apiProvider: apiProvider, logger: logger}
	args["channel_id"] = "C1"
	request := mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
	_, err := handler.ConversationsAddMessageHandler(context.Background(), request)
	require.NoError(t, err)
	return blocks
}

func TestUnitAddMessageSectionExpand(t *testing.T) {
	t.Run("markdown paragraphs are expanded", func(t *testing.T) {
		posted := postedBlocks(t, map[string]any{"text": "first\n\n- item\n\nsecond"})

		var blocks []struct {
			Type   string
			Expand bool
		}
		require.NoError(t, json.Unmarshal([]byte(posted), &blocks))
		require.Len(t, blocks, 3)
		for _, block := range blocks {
			assert.Equal(t, block.Type == "section", block.Expand, posted)
		}
	})

	t.Run("raw blocks are sent as given", func(t *testing.T) {
		raw := `[
			{"type":"section","text":{"type":"mrkdwn","text":"default"}},
			{"type":"section","text":{"type":"mrkdwn","text":"expanded"},"expand":true}
		]`
		assert.JSONEq(t, raw, postedBlocks(t, map[string]any{"blocks": raw}))
	})
}
