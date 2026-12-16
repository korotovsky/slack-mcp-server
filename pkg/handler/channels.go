package handler

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strings"

	"github.com/gocarina/gocsv"
	"github.com/korotovsky/slack-mcp-server/pkg/provider"
	"github.com/slack-go/slack"
	"github.com/korotovsky/slack-mcp-server/pkg/server/auth"
	"github.com/korotovsky/slack-mcp-server/pkg/text"
	"github.com/mark3labs/mcp-go/mcp"
	"go.uber.org/zap"
)

type Channel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Topic       string `json:"topic"`
	Purpose     string `json:"purpose"`
	MemberCount int    `json:"memberCount"`
	Cursor      string `json:"cursor"`
}

type ChannelsHandler struct {
	apiProvider *provider.ApiProvider
	validTypes  map[string]bool
	logger      *zap.Logger
}

func NewChannelsHandler(apiProvider *provider.ApiProvider, logger *zap.Logger) *ChannelsHandler {
	validTypes := make(map[string]bool, len(provider.AllChanTypes))
	for _, v := range provider.AllChanTypes {
		validTypes[v] = true
	}

	return &ChannelsHandler{
		apiProvider: apiProvider,
		validTypes:  validTypes,
		logger:      logger,
	}
}

func (ch *ChannelsHandler) ChannelsResource(ctx context.Context, request mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	ch.logger.Debug("ChannelsResource called", zap.Any("params", request.Params))

	// mark3labs/mcp-go does not support middlewares for resources.
	if authenticated, err := auth.IsAuthenticated(ctx, ch.apiProvider.ServerTransport(), ch.logger); !authenticated {
		ch.logger.Error("Authentication failed for channels resource", zap.Error(err))
		return nil, err
	}

	var channelList []Channel

	if ready, err := ch.apiProvider.IsReady(); !ready {
		ch.logger.Error("API provider not ready", zap.Error(err))
		return nil, err
	}

	ar, err := ch.apiProvider.Slack().AuthTest()
	if err != nil {
		ch.logger.Error("Auth test failed", zap.Error(err))
		return nil, err
	}

	ws, err := text.Workspace(ar.URL)
	if err != nil {
		ch.logger.Error("Failed to parse workspace from URL",
			zap.String("url", ar.URL),
			zap.Error(err),
		)
		return nil, fmt.Errorf("failed to parse workspace from URL: %v", err)
	}

	channels := ch.apiProvider.ProvideChannelsMaps().Channels
	ch.logger.Debug("Retrieved channels from provider", zap.Int("count", len(channels)))

	for _, channel := range channels {
		channelList = append(channelList, Channel{
			ID:          channel.ID,
			Name:        channel.Name,
			Topic:       channel.Topic,
			Purpose:     channel.Purpose,
			MemberCount: channel.MemberCount,
		})
	}

	csvBytes, err := gocsv.MarshalBytes(&channelList)
	if err != nil {
		ch.logger.Error("Failed to marshal channels to CSV", zap.Error(err))
		return nil, err
	}

	return []mcp.ResourceContents{
		mcp.TextResourceContents{
			URI:      "slack://" + ws + "/channels",
			MIMEType: "text/csv",
			Text:     string(csvBytes),
		},
	}, nil
}

func (ch *ChannelsHandler) ChannelsHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ch.logger.Debug("ChannelsHandler called")

	if ready, err := ch.apiProvider.IsReady(); !ready {
		ch.logger.Error("API provider not ready", zap.Error(err))
		return nil, err
	}

	sortType := strings.TrimSpace(strings.ToLower(request.GetString("sort", "")))
	types := request.GetString("channel_types", provider.PubChanType)
	cursor := request.GetString("cursor", "")
	limit := request.GetInt("limit", 0)
	query := request.GetString("query", "")
	queryTargets := request.GetString("query_targets", "")

	ch.logger.Debug("Request parameters",
		zap.String("sort", sortType),
		zap.String("channel_types", types),
		zap.String("cursor", cursor),
		zap.Int("limit", limit),
		zap.String("query", query),
		zap.String("query_targets", queryTargets),
	)

	// MCP Inspector v0.14.0 has issues with Slice type
	// introspection, so some type simplification makes sense here
	channelTypes := []string{}
	for _, t := range strings.Split(types, ",") {
		t = strings.TrimSpace(t)
		if ch.validTypes[t] {
			channelTypes = append(channelTypes, t)
		} else if t != "" {
			ch.logger.Warn("Invalid channel type ignored", zap.String("type", t))
		}
	}

	if len(channelTypes) == 0 {
		ch.logger.Debug("No valid channel types provided, using defaults")
		channelTypes = append(channelTypes, provider.PubChanType)
		channelTypes = append(channelTypes, provider.PrivateChanType)
	}

	ch.logger.Debug("Validated channel types", zap.Strings("types", channelTypes))

	sortType, err := resolveChannelsSort(sortType, channelTypes)
	if err != nil {
		return nil, err
	}
	ch.logger.Debug("Resolved sort", zap.String("sort", sortType))

	if limit == 0 {
		limit = 100
		ch.logger.Debug("Limit not provided, using default", zap.Int("limit", limit))
	}
	if limit > 999 {
		ch.logger.Warn("Limit exceeds maximum, capping to 999", zap.Int("requested", limit))
		limit = 999
	}

	var channelList []Channel

	allChannels := ch.apiProvider.ProvideChannelsMaps().Channels
	ch.logger.Debug("Total channels available", zap.Int("count", len(allChannels)))

	chans, nextcur := listChannels(allChannels, channelTypes, sortType, query, queryTargets, cursor, limit, ch.logger)

	ch.logger.Debug("Pagination results",
		zap.Int("returned_count", len(chans)),
		zap.Bool("has_next_page", nextcur != ""),
	)

	for _, channel := range chans {
		channelList = append(channelList, Channel{
			ID:          channel.ID,
			Name:        channel.Name,
			Topic:       channel.Topic,
			Purpose:     channel.Purpose,
			MemberCount: channel.MemberCount,
		})
	}

	if len(channelList) > 0 && nextcur != "" {
		channelList[len(channelList)-1].Cursor = nextcur
		ch.logger.Debug("Added cursor to last channel", zap.String("cursor", nextcur))
	}

	csvBytes, err := gocsv.MarshalBytes(&channelList)
	if err != nil {
		ch.logger.Error("Failed to marshal channels to CSV", zap.Error(err))
		return nil, err
	}

	return mcp.NewToolResultText(string(csvBytes)), nil
}

func (ch *ChannelsHandler) ChannelsMeHandler(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ch.logger.Debug("ChannelsMeHandler called")

	types := request.GetString("channel_types", "public_channel,private_channel")
	cursor := request.GetString("cursor", "")
	limit := request.GetInt("limit", 0)

	if limit == 0 {
		limit = 100
	}
	if limit > 999 {
		limit = 999
	}

	channelTypes := []string{}
	for _, t := range strings.Split(types, ",") {
		t = strings.TrimSpace(t)
		if ch.validTypes[t] {
			channelTypes = append(channelTypes, t)
		}
	}
	if len(channelTypes) == 0 {
		channelTypes = []string{provider.PubChanType, provider.PrivateChanType}
	}

	// Fetch channels via the Slack API, stopping as soon as we have enough
	// results and using the API's native cursor for pagination. This avoids
	// fetching every channel the user belongs to on large workspaces.
	usersMap := ch.apiProvider.ProvideUsersMap().Users
	var allChannels []provider.Channel
	var apiCursor string
	var slackNextCursor string

	if cursor != "" {
		apiCursor = cursor
	}

	for {
		params := &slack.GetConversationsForUserParameters{
			Types:           channelTypes,
			Limit:           200,
			Cursor:          apiCursor,
			ExcludeArchived: true,
		}
		channels, nextCursor, err := ch.apiProvider.Slack().GetConversationsForUserContext(ctx, params)
		if err != nil {
			ch.logger.Error("Failed to fetch user conversations", zap.Error(err))
			return nil, fmt.Errorf("failed to fetch your channels: %v", err)
		}

		for _, c := range channels {
			allChannels = append(allChannels, provider.MapChannelFromSlack(c, usersMap))
		}

		// Early exit: stop paginating through the Slack API once we have enough.
		if len(allChannels) >= limit {
			slackNextCursor = nextCursor
			break
		}

		if nextCursor == "" {
			break
		}
		apiCursor = nextCursor
	}

	ch.logger.Debug("Fetched member channels", zap.Int("count", len(allChannels)))

	// Truncate to limit and use the Slack API cursor.
	end := limit
	if end > len(allChannels) {
		end = len(allChannels)
	}
	var channelList []Channel
	for _, channel := range allChannels[:end] {
		channelList = append(channelList, Channel{
			ID:          channel.ID,
			Name:        channel.Name,
			Topic:       channel.Topic,
			Purpose:     channel.Purpose,
			MemberCount: channel.MemberCount,
		})
	}

	if len(channelList) > 0 && slackNextCursor != "" {
		channelList[len(channelList)-1].Cursor = slackNextCursor
	}

	csvBytes, err := gocsv.MarshalBytes(&channelList)
	if err != nil {
		return nil, err
	}

	return mcp.NewToolResultText(string(csvBytes)), nil
}

func filterChannelsByTypes(channels map[string]provider.Channel, types []string) []provider.Channel {
	logger := zap.L()

	var result []provider.Channel
	typeSet := make(map[string]bool)

	for _, t := range types {
		typeSet[t] = true
	}

	publicCount := 0
	privateCount := 0
	imCount := 0
	mpimCount := 0

	for _, ch := range channels {
		if typeSet["public_channel"] && !ch.IsPrivate && !ch.IsIM && !ch.IsMpIM {
			result = append(result, ch)
			publicCount++
		}
		if typeSet["private_channel"] && ch.IsPrivate && !ch.IsIM && !ch.IsMpIM {
			result = append(result, ch)
			privateCount++
		}
		if typeSet["im"] && ch.IsIM {
			result = append(result, ch)
			imCount++
		}
		if typeSet["mpim"] && ch.IsMpIM {
			result = append(result, ch)
			mpimCount++
		}
	}

	logger.Debug("Channel filtering complete",
		zap.Int("total_input", len(channels)),
		zap.Int("total_output", len(result)),
		zap.Int("public_channels", publicCount),
		zap.Int("private_channels", privateCount),
		zap.Int("ims", imCount),
		zap.Int("mpims", mpimCount),
	)

	return result
}

func filterChannelsByQuery(channels []provider.Channel, query string, targetSet map[string]bool) []provider.Channel {
	q := strings.ToLower(query)
	var result []provider.Channel
	for _, ch := range channels {
		if (targetSet["name"] && strings.Contains(strings.ToLower(ch.Name), q)) ||
			(targetSet["topic"] && strings.Contains(strings.ToLower(ch.Topic), q)) ||
			(targetSet["purpose"] && strings.Contains(strings.ToLower(ch.Purpose), q)) {
			result = append(result, ch)
		}
	}
	return result
}

// listChannels filters channels by type and optional query, sorts the whole
// result set, and only then returns the requested page.
func listChannels(
	all map[string]provider.Channel,
	channelTypes []string,
	sortType, query, queryTargets, cursor string,
	limit int,
	logger *zap.Logger,
) ([]provider.Channel, string) {
	channels := filterChannelsByTypes(all, channelTypes)
	logger.Debug("Channels after filtering by type", zap.Int("count", len(channels)))

	if query != "" {
		targetSet := parseQueryTargets(queryTargets, logger)
		channels = filterChannelsByQuery(channels, query, targetSet)
		logger.Debug("Channels after keyword filter", zap.Int("count", len(channels)))
	}

	sortChannels(channels, sortType)

	return paginateChannels(channels, cursor, limit)
}

const (
	sortPopularity = "popularity"
	sortNewest     = "newest"
)

// defaultQueryTargets is used when a query is given without query_targets.
// Purpose is included because DMs and group DMs carry participant names there
// (e.g. "Group DM with Alice, Bob"), which matters once an MPIM is renamed.
const defaultQueryTargets = "name,purpose"

// resolveChannelsSort validates the requested sort and picks a default when it
// is empty: "newest" when only DMs / group DMs are requested, "popularity"
// otherwise.
func resolveChannelsSort(sortType string, channelTypes []string) (string, error) {
	switch sortType {
	case sortPopularity, sortNewest:
		return sortType, nil
	case "":
	default:
		return "", fmt.Errorf("invalid sort %q: allowed values are '%s' and '%s'", sortType, sortPopularity, sortNewest)
	}

	if len(channelTypes) == 0 {
		return sortPopularity, nil
	}
	for _, t := range channelTypes {
		if t != "mpim" && t != "im" {
			return sortPopularity, nil
		}
	}
	return sortNewest, nil
}

// parseQueryTargets parses a comma-separated query_targets value. Empty input
// or input without any valid targets falls back to defaultQueryTargets.
func parseQueryTargets(queryTargets string, logger *zap.Logger) map[string]bool {
	validTargets := map[string]bool{"name": true, "topic": true, "purpose": true}
	parse := func(v string) map[string]bool {
		set := make(map[string]bool)
		for _, t := range strings.Split(v, ",") {
			t = strings.TrimSpace(strings.ToLower(t))
			if validTargets[t] {
				set[t] = true
			} else if t != "" {
				logger.Warn("Invalid query target ignored", zap.String("target", t))
			}
		}
		return set
	}

	targetSet := parse(queryTargets)
	if len(targetSet) == 0 {
		targetSet = parse(defaultQueryTargets)
	}
	return targetSet
}

// sortChannels sorts channels in place. It must run before pagination so that
// cursors walk a single global order.
func sortChannels(channels []provider.Channel, sortType string) {
	switch sortType {
	case sortNewest:
		// Created desc, then ID desc. Slack IDs grow roughly monotonically, so
		// the tie-break still yields newest-first for caches without Created.
		sort.SliceStable(channels, func(i, j int) bool {
			if channels[i].Created != channels[j].Created {
				return channels[i].Created > channels[j].Created
			}
			return channels[i].ID > channels[j].ID
		})
	case sortPopularity:
		sort.SliceStable(channels, func(i, j int) bool {
			if channels[i].MemberCount != channels[j].MemberCount {
				return channels[i].MemberCount > channels[j].MemberCount
			}
			return channels[i].ID < channels[j].ID
		})
	default:
		sort.SliceStable(channels, func(i, j int) bool {
			return channels[i].ID < channels[j].ID
		})
	}
}

// paginateChannels returns one page of an already-sorted slice. The cursor is
// the base64-encoded ID of the last channel on the previous page; an unknown
// cursor yields an empty page rather than restarting from the beginning.
func paginateChannels(channels []provider.Channel, cursor string, limit int) ([]provider.Channel, string) {
	logger := zap.L()

	startIndex := 0
	if cursor != "" {
		decoded, err := base64.StdEncoding.DecodeString(cursor)
		if err != nil {
			logger.Warn("Failed to decode cursor",
				zap.String("cursor", cursor),
				zap.Error(err),
			)
			return []provider.Channel{}, ""
		}
		lastID := string(decoded)
		startIndex = -1
		for i, ch := range channels {
			if ch.ID == lastID {
				startIndex = i + 1
				break
			}
		}
		logger.Debug("Decoded cursor",
			zap.String("cursor", cursor),
			zap.String("decoded_id", lastID),
			zap.Int("start_index", startIndex),
		)
		if startIndex < 0 {
			return []provider.Channel{}, ""
		}
	}

	if startIndex >= len(channels) {
		return []provider.Channel{}, ""
	}

	endIndex := startIndex + limit
	if endIndex > len(channels) {
		endIndex = len(channels)
	}

	paged := channels[startIndex:endIndex]

	var nextCursor string
	if endIndex < len(channels) {
		nextCursor = base64.StdEncoding.EncodeToString([]byte(channels[endIndex-1].ID))
		logger.Debug("Generated next cursor",
			zap.String("last_id", channels[endIndex-1].ID),
			zap.String("next_cursor", nextCursor),
		)
	}

	logger.Debug("Pagination complete",
		zap.Int("total_channels", len(channels)),
		zap.Int("start_index", startIndex),
		zap.Int("end_index", endIndex),
		zap.Int("page_size", len(paged)),
		zap.Bool("has_more", nextCursor != ""),
	)

	return paged, nextCursor
}
