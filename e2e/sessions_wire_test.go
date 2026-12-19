package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestSessionCompressedCodexAndRawStream(t *testing.T) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	input := encoder.EncodeAll([]byte(`{"model":"alias","input":"check compressed input","client_metadata":{"session_id":"compression","thread_id":"main"}}`), nil)
	raw := "event: response.output_text.delta\ndata: {\"output_index\":0,\"delta\":\"hello\"}\n\nevent: response.completed\ndata: {\"response\":{\"id\":\"final\"}}\n\n"
	wire := encoder.EncodeAll([]byte(raw), nil)
	f := startUnified(t, sessionConfig+"\ncapture_raw_sse=true", func(w http.ResponseWriter, r *http.Request) {
		if received(r) != string(input) || r.Header.Get("Content-Encoding") != "zstd" {
			t.Error("recording changed request")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Encoding", "zstd")
		w.Write(wire)
	}, archiveEnv)
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", bytes.NewReader(input))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Accept-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+recordingKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Equal(b, wire) {
		t.Fatal("response changed")
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	archived := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, archived, "check compressed input", "hello", `"type":"sse"`, `"response_id":"final"`)
}

func TestSessionRawStreamRespectsAttachmentPolicy(t *testing.T) {
	f := startUnified(t, sessionConfig+"\ncapture_raw_sse=true", func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":"IMAGE_BYTES"}]}}`)
		fmt.Fprintln(w)
	}, archiveEnv)
	_, out := codexPost(t, f, recordingKey, "image", `{"input":"draw"}`)
	if !strings.Contains(out, "IMAGE_BYTES") {
		t.Fatal("missing client image")
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, "attachment_omitted")
	if strings.Contains(raw, "IMAGE_BYTES") {
		t.Fatal("raw SSE bypassed attachment policy")
	}
}

func TestSessionRestoreAfterFlushedDisconnect(t *testing.T) {
	for _, encoding := range []string{"identity", "gzip", "zstd"} {
		for _, done := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/complete=%t", encoding, done), func(t *testing.T) {
				body := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"delivered text\"}\n\n"
				outcome, result := "client_cancelled", "incomplete"
				if done {
					body += "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_done\",\"status\":\"completed\"}}\n\n"
					outcome, result = "response", "completed"
				}
				wire := flushedStream(t, encoding, body)
				release := make(chan struct{})
				f := startUnified(t, sessionConfig, func(w http.ResponseWriter, r *http.Request) {
					received(r)
					w.Header().Set("Content-Type", "text/event-stream")
					if encoding != "identity" {
						w.Header().Set("Content-Encoding", encoding)
					}
					w.Write(wire)
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-release:
					}
				}, archiveEnv)
				defer close(release)
				req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"first message","stream":true}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+recordingKey)
				req.Header.Set("Originator", "codex_cli_rs")
				req.Header.Set("Session-Id", "disconnect")
				req.Header.Set("Accept-Encoding", "gzip,zstd")
				res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				receivedWire := make([]byte, len(wire))
				_, err = io.ReadFull(res.Body, receivedWire)
				res.Body.Close()
				if err != nil || !bytes.Equal(receivedWire, wire) {
					t.Fatal("stream delivery changed", err)
				}
				cookie := adminCookie(t, f)
				list := sessionIndex(t, f, cookie, 1)
				raw := sessionAction(t, f, cookie, list.Token, list.Items[0].ID, "export", 200)
				check(t, raw, "delivered text", `"outcome":"`+outcome+`"`, `"result":"`+result+`"`)
				_, file := downloadBranch(t, f, "")
				if !bytes.Contains(file, []byte("delivered text")) {
					t.Fatal("missing final message on resume")
				}
			})
		}
	}
}
