package handler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"
	slackGoUtil "github.com/takara2314/slack-go-util"
	"go.uber.org/zap"
)

// maxSectionTextChars is Slack's limit for the text of one section block.
const maxSectionTextChars = 3000

var (
	attachmentReadyTimeout = 30 * time.Second
	attachmentPollInterval = 500 * time.Millisecond
	attachmentPostBackoff  = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
)

// Image blocks accept only these Slack file types.
var attachableImageExtensions = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true}

type imageAttachment struct {
	path string
	name string
	size int
}

func parseImageAttachments(args map[string]any) ([]imageAttachment, error) {
	raw, ok := args["attachments"]
	if !ok || raw == nil {
		return nil, nil
	}
	var paths []string
	switch v := raw.(type) {
	case []string:
		paths = v
	case []any:
		for _, item := range v {
			path, ok := item.(string)
			if !ok {
				return nil, errors.New("attachments must be an array of file paths")
			}
			paths = append(paths, path)
		}
	default:
		return nil, errors.New("attachments must be an array of file paths")
	}

	images := make([]imageAttachment, 0, len(paths))
	for _, path := range paths {
		if !attachableImageExtensions[strings.ToLower(filepath.Ext(path))] {
			return nil, fmt.Errorf("attachment %q: Slack image blocks support only png, jpg, jpeg, and gif files", path)
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("attachment: %w", err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, fmt.Errorf("attachment %q: must be a non-empty regular file", path)
		}
		images = append(images, imageAttachment{path: path, name: filepath.Base(path), size: int(info.Size())})
	}
	return images, nil
}

// validateAttachmentText rejects text that cannot fit the section block it is
// rendered into when the message carries images.
func validateAttachmentText(body messageBody) error {
	if body.blocks != nil || body.contentType == "text/markdown" {
		return nil
	}
	if n := utf8.RuneCountInString(body.text); n > maxSectionTextChars {
		return fmt.Errorf("with attachments, %s text must be at most %d characters (got %d); post the longer text as a separate message", body.contentType, maxSectionTextChars, n)
	}
	return nil
}

// uploadImages uploads files privately to the token's identity and returns
// their IDs once Slack has processed them, so image blocks can reference them.
func (ch *ConversationsHandler) uploadImages(ctx context.Context, images []imageAttachment) ([]string, error) {
	api := ch.apiProvider.Slack()
	files := make([]slack.FileSummary, 0, len(images))
	for _, image := range images {
		upload, err := api.GetUploadURLExternalContext(ctx, slack.GetUploadURLExternalParameters{
			FileName: image.name,
			FileSize: image.size,
			AltTxt:   image.name,
		})
		if err != nil {
			return nil, fmt.Errorf("files.getUploadURLExternal %s: %w", image.name, err)
		}
		if err := api.UploadToURL(ctx, slack.UploadToURLParameters{
			UploadURL: upload.UploadURL,
			File:      image.path,
			Filename:  image.name,
		}); err != nil {
			return nil, fmt.Errorf("upload %s: %w", image.name, err)
		}
		files = append(files, slack.FileSummary{ID: upload.FileID, Title: image.name})
	}
	if _, err := api.CompleteUploadExternalContext(ctx, slack.CompleteUploadExternalParameters{Files: files}); err != nil {
		return nil, fmt.Errorf("files.completeUploadExternal: %w", err)
	}

	ids := make([]string, 0, len(files))
	for _, file := range files {
		if err := ch.waitForProcessedFile(ctx, file.ID); err != nil {
			return nil, err
		}
		ids = append(ids, file.ID)
	}
	return ids, nil
}

// waitForProcessedFile polls files.info until Slack sets the mimetype; an image
// block that references a file before then fails with invalid_blocks.
func (ch *ConversationsHandler) waitForProcessedFile(ctx context.Context, fileID string) error {
	deadline := time.Now().Add(attachmentReadyTimeout)
	for {
		file, _, _, err := ch.apiProvider.Slack().GetFileInfoContext(ctx, fileID, 0, 0)
		if err != nil {
			return fmt.Errorf("files.info %s: %w", fileID, err)
		}
		if file.Mimetype != "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("slack did not finish processing file %s within %s", fileID, attachmentReadyTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(attachmentPollInterval):
		}
	}
}

// attachmentMessageOptions renders the body as blocks followed by one image
// block per uploaded file. Blocks replace message text, so text moves into a block.
func (ch *ConversationsHandler) attachmentMessageOptions(body messageBody, fileIDs []string, images []imageAttachment) []slack.MsgOption {
	var blocks []slack.Block
	switch {
	case body.blocks != nil:
		blocks = append(blocks, body.blocks...)
	case body.text == "":
	case body.contentType == "text/markdown":
		converted, err := slackGoUtil.ConvertMarkdownTextToBlocks(body.text)
		if err != nil {
			ch.logger.Warn("Markdown parsing error", zap.Error(err))
			blocks = append(blocks, slack.NewSectionBlock(slack.NewTextBlockObject(slack.PlainTextType, body.text, false, false), nil, nil))
		} else {
			blocks = append(blocks, converted...)
		}
	case body.contentType == "text/mrkdwn":
		blocks = append(blocks, slack.NewSectionBlock(slack.NewTextBlockObject(slack.MarkdownType, body.text, false, false), nil, nil))
	default:
		blocks = append(blocks, slack.NewSectionBlock(slack.NewTextBlockObject(slack.PlainTextType, body.text, false, false), nil, nil))
	}

	names := make([]string, len(images))
	for i, image := range images {
		names[i] = image.name
		blocks = append(blocks, slack.NewImageBlockSlackFile(&slack.SlackFileObject{ID: fileIDs[i]}, image.name, "", nil))
	}
	fallback := body.text
	if fallback == "" {
		fallback = "Attached: " + strings.Join(names, ", ")
	}
	return []slack.MsgOption{slack.MsgOptionBlocks(blocks...), slack.MsgOptionText(fallback, false)}
}

// postMessageWithFiles retries while Slack still rejects a freshly processed
// file as an invalid slack_file.
func (ch *ConversationsHandler) postMessageWithFiles(ctx context.Context, channel string, options []slack.MsgOption) (string, string, error) {
	for attempt := 0; ; attempt++ {
		respChannel, respTimestamp, err := ch.apiProvider.Slack().PostMessageContext(ctx, channel, options...)
		if err == nil || attempt >= len(attachmentPostBackoff) || !isSlackFileNotReady(err) {
			return respChannel, respTimestamp, err
		}
		ch.logger.Debug("Slack file not ready for image block; retrying", zap.Int("attempt", attempt+1), zap.Error(err))
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(attachmentPostBackoff[attempt]):
		}
	}
}

func isSlackFileNotReady(err error) bool {
	var slackErr slack.SlackErrorResponse
	if !errors.As(err, &slackErr) || slackErr.Err != "invalid_blocks" {
		return false
	}
	for _, message := range slackErr.ResponseMetadata.Messages {
		if strings.Contains(message, "slack_file") {
			return true
		}
	}
	return false
}
