package handler

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/korotovsky/slack-mcp-server/pkg/provider"
	"github.com/korotovsky/slack-mcp-server/pkg/test/util"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type testEnv struct {
	mcpClient *client.Client
	ctx       context.Context
}

type matchingRule struct {
	csvFieldName    string
	csvFieldValueRE string
}

func setupTestEnv(t *testing.T) (*testEnv, func()) {
	t.Helper()

	sseKey := uuid.New().String()
	require.NotEmpty(t, sseKey, "sseKey must be generated for integration tests")

	cfg := util.MCPConfig{
		SSEKey:             sseKey,
		MessageToolEnabled: true,
		MessageToolMark:    true,
	}

	mcpServer, err := util.SetupMCP(cfg)
	require.NoError(t, err, "Failed to set up MCP server")

	fwd, err := util.SetupForwarding(context.Background(), "http://"+mcpServer.Host+":"+strconv.Itoa(mcpServer.Port))
	require.NoError(t, err, "Failed to set up ngrok forwarding")

	sseURL := fmt.Sprintf("%s://%s/sse", fwd.URL.Scheme, fwd.URL.Host)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)

	mcpClient, err := client.NewSSEMCPClient(sseURL,
		client.WithHeaders(map[string]string{
			"Authorization": "Bearer " + sseKey,
		}),
	)
	require.NoError(t, err, "Failed to create MCP client")

	err = mcpClient.Start(ctx)
	require.NoError(t, err, "Failed to start MCP client")

	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{
		Name:    "channels-test-client",
		Version: "1.0.0",
	}
	initReq.Params.Capabilities = mcp.ClientCapabilities{}

	_, err = mcpClient.Initialize(ctx, initReq)
	require.NoError(t, err, "Failed to initialize MCP client")

	cleanup := func() {
		cancel()
		mcpClient.Close()
		fwd.Shutdown()
		mcpServer.Shutdown()
	}

	return &testEnv{
		mcpClient: mcpClient,
		ctx:       ctx,
	}, cleanup
}

func runChannelTest(t *testing.T, env *testEnv, channelType string, expectedChannels []matchingRule) {
	t.Helper()

	callReq := mcp.CallToolRequest{}
	callReq.Params.Name = "channels_list"
	callReq.Params.Arguments = map[string]any{
		"channel_types": channelType,
	}

	result, err := env.mcpClient.CallTool(env.ctx, callReq)
	require.NoError(t, err, "Tool call failed")
	require.NotNil(t, result, "Tool result is nil")
	require.False(t, result.IsError, "Tool returned error")

	var toolOutput strings.Builder
	for _, content := range result.Content {
		if textContent, ok := content.(mcp.TextContent); ok {
			toolOutput.WriteString(textContent.Text)
		}
	}

	require.NotEmpty(t, toolOutput.String(), "No tool output captured")

	reader := csv.NewReader(strings.NewReader(toolOutput.String()))
	rows, err := reader.ReadAll()
	require.NoError(t, err, "Failed to parse CSV")
	require.GreaterOrEqual(t, len(rows), 1, "CSV must have at least a header row")

	header := rows[0]
	dataRows := rows[1:]
	colIndex := map[string]int{}
	for i, col := range header {
		colIndex[col] = i
	}

	for _, rule := range expectedChannels {
		idx, ok := colIndex[rule.csvFieldName]
		require.Truef(t, ok, "CSV did not contain column %q, toolOutput: %q", rule.csvFieldName, toolOutput.String())

		re, err := regexp.Compile(rule.csvFieldValueRE)
		require.NoErrorf(t, err, "Invalid regex %q", rule.csvFieldValueRE)

		found := false
		for _, row := range dataRows {
			if idx < len(row) && re.MatchString(row[idx]) {
				found = true
				break
			}
		}
		assert.Truef(t, found, "No row in column %q matched %q; full CSV:\n%s",
			rule.csvFieldName, rule.csvFieldValueRE, toolOutput.String())
	}
}

func TestIntegrationChannelsListQueryFilter(t *testing.T) {
	env, cleanup := setupTestEnv(t)
	defer cleanup()

	callReq := mcp.CallToolRequest{}
	callReq.Params.Name = "channels_list"
	callReq.Params.Arguments = map[string]any{
		"channel_types": "public_channel",
		"query":         "testcase",
		"query_targets": "name",
	}

	result, err := env.mcpClient.CallTool(env.ctx, callReq)
	require.NoError(t, err, "Tool call failed")
	require.NotNil(t, result, "Tool result is nil")
	require.False(t, result.IsError, "Tool returned error")

	var toolOutput strings.Builder
	for _, content := range result.Content {
		if textContent, ok := content.(mcp.TextContent); ok {
			toolOutput.WriteString(textContent.Text)
		}
	}

	reader := csv.NewReader(strings.NewReader(toolOutput.String()))
	rows, err := reader.ReadAll()
	require.NoError(t, err, "Failed to parse CSV")
	require.GreaterOrEqual(t, len(rows), 1, "CSV must have at least a header row")

	nameIdx := -1
	for i, col := range rows[0] {
		if col == "Name" {
			nameIdx = i
			break
		}
	}
	require.NotEqualf(t, -1, nameIdx, "CSV did not contain Name column; header: %v", rows[0])

	dataRows := rows[1:]
	for _, row := range dataRows {
		require.Less(t, nameIdx, len(row), "row shorter than Name column index")
		name := strings.ToLower(row[nameIdx])
		assert.Containsf(t, name, "testcase",
			"Expected all results to match query 'testcase', got: %s", row[nameIdx])
		assert.NotContainsf(t, name, "general",
			"Expected #general to be filtered out, but found: %s", row[nameIdx])
	}
	assert.GreaterOrEqual(t, len(dataRows), 3, "Expected at least testcase-1, testcase-2, testcase-3")
}

func TestIntegrationPublicChannelsList(t *testing.T) {
	env, cleanup := setupTestEnv(t)
	defer cleanup()

	expectedChannels := []matchingRule{
		{csvFieldName: "Name", csvFieldValueRE: `^#general$`},
		{csvFieldName: "Name", csvFieldValueRE: `^#testcase-1$`},
		{csvFieldName: "Name", csvFieldValueRE: `^#testcase-2$`},
		{csvFieldName: "Name", csvFieldValueRE: `^#testcase-3$`},
	}

	runChannelTest(t, env, "public_channel", expectedChannels)
}

func TestIntegrationPrivateChannelsList(t *testing.T) {
	env, cleanup := setupTestEnv(t)
	defer cleanup()

	expectedChannels := []matchingRule{
		{csvFieldName: "Name", csvFieldValueRE: `^#testcase-4$`},
	}

	runChannelTest(t, env, "private_channel", expectedChannels)
}

// --- Unit tests for channels_list sorting, pagination and query targets ---

func channelsMap(chans ...provider.Channel) map[string]provider.Channel {
	m := make(map[string]provider.Channel, len(chans))
	for _, c := range chans {
		m[c.ID] = c
	}
	return m
}

func channelIDs(chans []provider.Channel) []string {
	ids := make([]string, 0, len(chans))
	for _, c := range chans {
		ids = append(ids, c.ID)
	}
	return ids
}

// collectAllPages walks every page via cursors and returns per-page IDs.
func collectAllPages(t *testing.T, all map[string]provider.Channel, types []string, sortType, query, targets string, limit int) [][]string {
	t.Helper()
	var pages [][]string
	cursor := ""
	for i := 0; i < 100; i++ {
		page, next := listChannels(all, types, sortType, query, targets, cursor, limit, zap.NewNop())
		pages = append(pages, channelIDs(page))
		if next == "" {
			return pages
		}
		require.NotEmpty(t, page, "non-empty cursor must come with a non-empty page")
		decoded, err := base64.StdEncoding.DecodeString(next)
		require.NoError(t, err)
		assert.Equal(t, page[len(page)-1].ID, string(decoded), "cursor must encode last ID of page")
		cursor = next
	}
	t.Fatal("pagination did not terminate")
	return nil
}

func mpimFixture() map[string]provider.Channel {
	return channelsMap(
		provider.Channel{ID: "G001", Name: "@mpdm-a--b-1", IsMpIM: true, MemberCount: 9, Created: 1000},
		provider.Channel{ID: "G002", Name: "@mpdm-a--c-1", IsMpIM: true, MemberCount: 3, Created: 5000},
		provider.Channel{ID: "G003", Name: "@mpdm-b--c-1", IsMpIM: true, MemberCount: 3, Created: 3000},
		// Same Created: tie-break by ID desc.
		provider.Channel{ID: "G004", Name: "@mpdm-c--d-1", IsMpIM: true, MemberCount: 4, Created: 3000},
		// Old cache entries without Created: newest IDs first.
		provider.Channel{ID: "G005", Name: "@mpdm-d--e-1", IsMpIM: true, MemberCount: 5},
		provider.Channel{ID: "G006", Name: "@mpdm-e--f-1", IsMpIM: true, MemberCount: 6},
		// Non-MPIM channels must be filtered out.
		provider.Channel{ID: "C001", Name: "#general", MemberCount: 100, Created: 9999},
		provider.Channel{ID: "D001", Name: "@alice", IsIM: true, MemberCount: 2, Created: 9000},
	)
}

func TestUnitResolveChannelsSort(t *testing.T) {
	cases := []struct {
		name    string
		sort    string
		types   []string
		want    string
		wantErr bool
	}{
		{"mpim only defaults newest", "", []string{"mpim"}, "newest", false},
		{"im only defaults newest", "", []string{"im"}, "newest", false},
		{"im+mpim defaults newest", "", []string{"im", "mpim"}, "newest", false},
		{"public defaults popularity", "", []string{"public_channel"}, "popularity", false},
		{"mixed defaults popularity", "", []string{"mpim", "private_channel"}, "popularity", false},
		{"explicit popularity on mpim", "popularity", []string{"mpim"}, "popularity", false},
		{"explicit newest on public", "newest", []string{"public_channel"}, "newest", false},
		{"unknown rejected", "alphabetical", []string{"public_channel"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveChannelsSort(tc.sort, tc.types)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestUnitChannelsListMpimDefaultNewestSortedBeforePagination(t *testing.T) {
	types := []string{"mpim"}
	sortType, err := resolveChannelsSort("", types)
	require.NoError(t, err)
	require.Equal(t, "newest", sortType)

	pages := collectAllPages(t, mpimFixture(), types, sortType, "", "", 2)

	assert.Equal(t, [][]string{
		{"G002", "G004"}, // Created 5000, then 3000 (G004 > G003 by ID)
		{"G003", "G001"}, // Created 3000, 1000
		{"G006", "G005"}, // Created 0: ID desc
	}, pages)
}

func TestUnitChannelsListPublicDefaultPopularitySortedBeforePagination(t *testing.T) {
	all := channelsMap(
		provider.Channel{ID: "C001", Name: "#a", MemberCount: 5},
		provider.Channel{ID: "C002", Name: "#b", MemberCount: 50},
		provider.Channel{ID: "C003", Name: "#c", MemberCount: 10},
		provider.Channel{ID: "C004", Name: "#d", MemberCount: 50}, // tie with C002: ID asc
		provider.Channel{ID: "C005", Name: "#e", MemberCount: 1},
		provider.Channel{ID: "C006", Name: "#priv", MemberCount: 999, IsPrivate: true},
		provider.Channel{ID: "G001", Name: "@mpdm", MemberCount: 500, IsMpIM: true},
	)
	types := []string{"public_channel"}
	sortType, err := resolveChannelsSort("", types)
	require.NoError(t, err)
	require.Equal(t, "popularity", sortType)

	pages := collectAllPages(t, all, types, sortType, "", "", 2)

	// Before the fix each page was ID-ordered and only sorted locally, so the
	// most popular channel could land on a later page.
	assert.Equal(t, [][]string{
		{"C002", "C004"},
		{"C003", "C001"},
		{"C005"},
	}, pages)
}

func TestUnitChannelsListCursorDoesNotRestart(t *testing.T) {
	all := mpimFixture()
	types := []string{"mpim"}

	t.Run("cursor at last element", func(t *testing.T) {
		// G005 is last in newest order.
		cur := base64.StdEncoding.EncodeToString([]byte("G005"))
		page, next := listChannels(all, types, "newest", "", "", cur, 10, zap.NewNop())
		assert.Empty(t, page)
		assert.Empty(t, next)
	})

	t.Run("unknown cursor id", func(t *testing.T) {
		cur := base64.StdEncoding.EncodeToString([]byte("G999"))
		page, next := listChannels(all, types, "newest", "", "", cur, 10, zap.NewNop())
		assert.Empty(t, page)
		assert.Empty(t, next)
	})

	t.Run("cursor id filtered out by type", func(t *testing.T) {
		cur := base64.StdEncoding.EncodeToString([]byte("C001"))
		page, next := listChannels(all, types, "newest", "", "", cur, 10, zap.NewNop())
		assert.Empty(t, page)
		assert.Empty(t, next)
	})

	t.Run("undecodable cursor", func(t *testing.T) {
		page, next := listChannels(all, types, "newest", "", "", "%%%not-base64", 10, zap.NewNop())
		assert.Empty(t, page)
		assert.Empty(t, next)
	})

	t.Run("exact last page has no next cursor", func(t *testing.T) {
		pages := collectAllPages(t, all, types, "newest", "", "", 3)
		assert.Equal(t, [][]string{{"G002", "G004", "G003"}, {"G001", "G006", "G005"}}, pages)
	})
}

func TestUnitChannelsListPaginatePreservesOrder(t *testing.T) {
	chans := []provider.Channel{{ID: "C3"}, {ID: "C1"}, {ID: "C2"}}
	page, next := paginateChannels(chans, "", 2)
	assert.Equal(t, []string{"C3", "C1"}, channelIDs(page))
	page, next = paginateChannels(chans, next, 2)
	assert.Equal(t, []string{"C2"}, channelIDs(page))
	assert.Empty(t, next)
}

func renamedMpimFixture() map[string]provider.Channel {
	return channelsMap(
		provider.Channel{
			ID: "G100", Name: "@khala-alex-setup", IsMpIM: true, MemberCount: 3, Created: 2000,
			Purpose: "Group DM with Alex Example, Katrina Sample, Zaar Tester",
		},
		provider.Channel{
			ID: "G101", Name: "@mpdm-alex--bob-1", IsMpIM: true, MemberCount: 2, Created: 1000,
			Purpose: "Group DM with Alex Example, Bob Builder",
		},
		provider.Channel{
			ID: "G102", Name: "@mpdm-katrina--bob-1", IsMpIM: true, MemberCount: 2, Created: 500,
			Purpose: "Group DM with Someone Else, Bob Builder",
		},
	)
}

func TestUnitChannelsListQueryDefaultsToNameAndPurpose(t *testing.T) {
	all := renamedMpimFixture()
	types := []string{"mpim"}

	// "katrina" appears in G100's purpose (renamed MPIM) and G102's name.
	page, next := listChannels(all, types, "newest", "katrina", "", "", 100, zap.NewNop())
	assert.Equal(t, []string{"G100", "G102"}, channelIDs(page))
	assert.Empty(t, next)

	// Purpose-only match, case-insensitive.
	page, _ = listChannels(all, types, "newest", "ZAAR", "", "", 100, zap.NewNop())
	assert.Equal(t, []string{"G100"}, channelIDs(page))

	// Invalid-only targets also fall back to the default.
	page, _ = listChannels(all, types, "newest", "zaar", "bogus", "", 100, zap.NewNop())
	assert.Equal(t, []string{"G100"}, channelIDs(page))
}

func TestUnitChannelsListExplicitNameTargetRestrictsToName(t *testing.T) {
	all := renamedMpimFixture()
	types := []string{"mpim"}

	page, _ := listChannels(all, types, "newest", "katrina", "name", "", 100, zap.NewNop())
	assert.Equal(t, []string{"G102"}, channelIDs(page))

	page, _ = listChannels(all, types, "newest", "zaar", "name", "", 100, zap.NewNop())
	assert.Empty(t, page)

	page, _ = listChannels(all, types, "newest", "zaar", "purpose", "", 100, zap.NewNop())
	assert.Equal(t, []string{"G100"}, channelIDs(page))
}

func TestUnitParseQueryTargets(t *testing.T) {
	assert.Equal(t, map[string]bool{"name": true, "purpose": true}, parseQueryTargets("", zap.NewNop()))
	assert.Equal(t, map[string]bool{"name": true}, parseQueryTargets("name", zap.NewNop()))
	assert.Equal(t, map[string]bool{"topic": true, "purpose": true}, parseQueryTargets(" Topic , PURPOSE ", zap.NewNop()))
	assert.Equal(t, map[string]bool{"name": true, "purpose": true}, parseQueryTargets("nope", zap.NewNop()))
}
