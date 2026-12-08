package cmds

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/paymog/slack-cli/internal/config"
)

// fakeSlack serves auth.test plus one Slack write method through the CONNECT
// proxy the provider uses, and returns the forms posted to that method.
func fakeSlack(t *testing.T, method, response string) <-chan url.Values {
	t.Helper()
	posts := make(chan url.Values, 1)
	fakeSlackAPI(t, map[string]http.HandlerFunc{
		"/api/" + method: func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			posts <- r.PostForm
			io.WriteString(w, response)
		},
	})
	return posts
}

// fakeSlackAPI serves auth.test plus the given paths through the CONNECT proxy
// the provider uses; any other path fails the test.
func fakeSlackAPI(t *testing.T, handlers map[string]http.HandlerFunc) {
	t.Helper()
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/auth.test" {
			io.WriteString(w, `{"ok":true,"url":"https://example.slack.com/","team_id":"T123","user_id":"U123"}`)
			return
		}
		if handler, ok := handlers[r.URL.Path]; ok {
			handler(w, r)
			return
		}
		t.Errorf("unexpected API call: %s", r.URL.Path)
		http.Error(w, "unexpected API call", http.StatusNotFound)
	}))
	t.Cleanup(api.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("unexpected proxy method: %s", r.Method)
			http.Error(w, "CONNECT required", http.StatusBadRequest)
			return
		}
		upstream, err := net.Dial("tcp", api.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			http.Error(w, "dial failed", http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go io.Copy(upstream, conn)
		io.Copy(conn, upstream)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("SLACK_MCP_PROXY", proxy.URL)
	t.Setenv("SLACK_MCP_CUSTOM_TLS", "")
	t.Setenv("SLACK_MCP_SERVER_CA", "")
	t.Setenv("SLACK_MCP_SERVER_CA_INSECURE", "1")
	t.Setenv("SLACK_MCP_ADD_MESSAGE_TOOL", "C123")
	t.Setenv("SLACK_MCP_ADD_MESSAGE_MARK", "")
	t.Setenv("SLACK_MCP_GOVSLACK", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("SLACK_MCP_XOXP_TOKEN", "")
	t.Setenv("SLACK_MCP_XOXB_TOKEN", "xoxb-test")
	t.Setenv("SLACK_MCP_XOXC_TOKEN", "")
	t.Setenv("SLACK_MCP_XOXD_TOKEN", "")
}

func receivedForm(t *testing.T, posts <-chan url.Values) url.Values {
	t.Helper()
	select {
	case posted := <-posts:
		return posted
	default:
		t.Fatal("no Slack write request was sent")
		return nil
	}
}

func TestUnitAddFileAsNativeSlackText(t *testing.T) {
	body := "*Findings*\n\n• Keep `code` and $HOME literal.\n• Do not decode \\n inside examples.\n"
	path := filepath.Join(t.TempDir(), "reply.txt")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	posts := fakeSlack(t, "chat.postMessage", `{"ok":true,"channel":"C123","ts":"1700.2"}`)
	cmd := conversationsAddCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"C123", "--thread-ts", "1700.1", "--text-file", path, "--content-type", "text/mrkdwn"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	posted := receivedForm(t, posts)
	if posted.Get("text") != body || posted.Get("blocks") != "" || posted.Get("mrkdwn") == "false" {
		t.Fatalf("expected native Slack text without blocks, got %v", posted)
	}
	if posted.Get("thread_ts") != "1700.1" {
		t.Fatalf("wrong thread: %v", posted)
	}
	var result map[string]string
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["ts"] != "1700.2" {
		t.Fatalf("posted timestamp missing: %v", result)
	}
}

// chat.update retains a message's previous blocks unless blocks are sent, so a
// text edit of a Block Kit message must clear them or the old content stays.
func TestUnitEditTextClearsPreviousBlocks(t *testing.T) {
	body := "fixed: <@U1> only\n"
	path := filepath.Join(t.TempDir(), "edit.txt")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	posts := fakeSlack(t, "chat.update", `{"ok":true,"channel":"C123","ts":"1700.2","text":"fixed"}`)
	cmd := conversationsEditCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"C123", "1700.2", "--text-file", path, "--content-type", "text/mrkdwn"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	posted := receivedForm(t, posts)
	if posted.Get("ts") != "1700.2" || posted.Get("channel") != "C123" {
		t.Fatalf("edit targeted the wrong message: %v", posted)
	}
	if posted.Get("text") != body || posted.Get("blocks") != "[]" {
		t.Fatalf("expected replacement text with blocks cleared, got %v", posted)
	}
	var result map[string]string
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["ts"] != "1700.2" {
		t.Fatalf("edited timestamp missing: %v", result)
	}
}

func TestUnitEditRequiresWritePolicyForChannel(t *testing.T) {
	fakeSlack(t, "chat.update", `{"ok":true}`)
	t.Setenv("SLACK_MCP_ADD_MESSAGE_TOOL", "C999")
	cmd := conversationsEditCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	cmd.SetArgs([]string{"C123", "1700.2", "-t", "nope"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected edit outside the SLACK_MCP_ADD_MESSAGE_TOOL allowlist to be refused")
	}
}

func TestUnitAddMissingTextFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	cmd := conversationsAddCommand(&config.Config{})
	cmd.SetArgs([]string{"C123", "--text-file", path})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected file-not-found error, got %v", err)
	}
}

// Slack rejects an image block until the uploaded file is processed, so the
// post waits for files.info to report a mimetype and retries invalid_blocks.
func TestUnitAddUploadsImagesPrivatelyAndPostsImageBlocks(t *testing.T) {
	image := []byte("\x89PNG fake image")
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, image, 0600); err != nil {
		t.Fatal(err)
	}
	var uploaded []byte
	var completed url.Values
	var posted []url.Values
	infoCalls := 0
	fakeSlackAPI(t, map[string]http.HandlerFunc{
		"/api/files.getUploadURLExternal": func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			if r.PostForm.Get("filename") != "shot.png" || r.PostForm.Get("length") != strconv.Itoa(len(image)) {
				t.Errorf("wrong upload request: %v", r.PostForm)
			}
			io.WriteString(w, `{"ok":true,"upload_url":"https://files.slack.com/upload/v1/abc","file_id":"F1"}`)
		},
		"/upload/v1/abc": func(w http.ResponseWriter, r *http.Request) {
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			uploaded, _ = io.ReadAll(file)
			io.WriteString(w, "OK")
		},
		"/api/files.completeUploadExternal": func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			completed = r.PostForm
			io.WriteString(w, `{"ok":true,"files":[{"id":"F1","title":"shot.png"}]}`)
		},
		"/api/files.info": func(w http.ResponseWriter, r *http.Request) {
			infoCalls++
			if infoCalls == 1 {
				io.WriteString(w, `{"ok":true,"file":{"id":"F1","mimetype":""}}`)
				return
			}
			io.WriteString(w, `{"ok":true,"file":{"id":"F1","mimetype":"image/png"}}`)
		},
		"/api/chat.postMessage": func(w http.ResponseWriter, r *http.Request) {
			r.ParseForm()
			posted = append(posted, r.PostForm)
			if len(posted) == 1 {
				io.WriteString(w, `{"ok":false,"error":"invalid_blocks","response_metadata":{"messages":["[ERROR] invalid slack file [json-pointer:/blocks/1/slack_file]"]}}`)
				return
			}
			io.WriteString(w, `{"ok":true,"channel":"C123","ts":"1700.2"}`)
		},
	})
	cmd := conversationsAddCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetArgs([]string{"C123", "--thread-ts", "1700.1", "-t", "*Before* and after", "--content-type", "text/mrkdwn", "--attach", path})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(uploaded, image) {
		t.Fatalf("uploaded bytes differ: %q", uploaded)
	}
	if completed.Get("channel_id") != "" || !strings.Contains(completed.Get("files"), `"F1"`) {
		t.Fatalf("upload must complete privately for F1, got %v", completed)
	}
	if infoCalls != 2 {
		t.Fatalf("expected to poll files.info until processed, got %d calls", infoCalls)
	}
	if len(posted) != 2 {
		t.Fatalf("expected one retry after invalid slack file, got %d posts", len(posted))
	}
	final := posted[1]
	if final.Get("thread_ts") != "1700.1" || final.Get("text") != "*Before* and after" {
		t.Fatalf("wrong thread or fallback text: %v", final)
	}
	var blocks []map[string]any
	if err := json.Unmarshal([]byte(final.Get("blocks")), &blocks); err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 2 || blocks[0]["type"] != "section" || blocks[1]["type"] != "image" {
		t.Fatalf("expected text section then image block, got %s", final.Get("blocks"))
	}
	section := blocks[0]["text"].(map[string]any)
	if section["type"] != "mrkdwn" || section["text"] != "*Before* and after" {
		t.Fatalf("text/mrkdwn must render as a mrkdwn section, got %v", section)
	}
	if file := blocks[1]["slack_file"].(map[string]any); file["id"] != "F1" || blocks[1]["alt_text"] != "shot.png" {
		t.Fatalf("image block must reference F1, got %v", blocks[1])
	}
	var result map[string]string
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["ts"] != "1700.2" {
		t.Fatalf("posted timestamp missing: %v", result)
	}
}

func TestUnitAddRejectsUnsupportedAttachmentBeforeUpload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "diagram.svg")
	if err := os.WriteFile(path, []byte("<svg/>"), 0600); err != nil {
		t.Fatal(err)
	}
	fakeSlackAPI(t, nil)
	t.Setenv("SLACK_MCP_ADD_MESSAGE_TOOL", "C123")
	cmd := conversationsAddCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	cmd.SetArgs([]string{"C123", "-t", "see", "--attach", path})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "png, jpg, jpeg, and gif") {
		t.Fatalf("expected unsupported image type error, got %v", err)
	}
}

func TestUnitAddRejectsLongNativeTextWithAttachment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(path, []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	fakeSlackAPI(t, nil)
	t.Setenv("SLACK_MCP_ADD_MESSAGE_TOOL", "C123")
	cmd := conversationsAddCommand(&config.Config{XOXB: "xoxb-test", NoCache: true})
	cmd.SetArgs([]string{"C123", "-t", strings.Repeat("é", 3001), "--content-type", "text/mrkdwn", "--attach", path})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "at most 3000") {
		t.Fatalf("expected section text limit error, got %v", err)
	}
}
