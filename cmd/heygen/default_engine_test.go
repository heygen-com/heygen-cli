package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// videoCreateServer answers POST /v3/videos with statuses[i] for the i-th
// request and records each request body.
func videoCreateServer(t *testing.T, statuses ...int) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v3/videos" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, body)
		if len(bodies) > len(statuses) {
			t.Errorf("unexpected request %d: %v", len(bodies), body)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		status := statuses[len(bodies)-1]
		w.WriteHeader(status)
		if status >= 400 {
			_, _ = w.Write([]byte(`{"error":{"code":"resolution_not_allowed","message":"Your current plan does not support 1080p video."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"video_id":"video-1","status":"waiting"}}`))
	}))
	t.Cleanup(server.Close)
	return server, &bodies
}

// The API owns the default engine for CLI requests, so `video create` adds no
// engine and sends a refused request once: a resend would be refused the same way.
func TestVideoCreateSendsBodyAsWrittenOnce(t *testing.T) {
	server, bodies := videoCreateServer(t, http.StatusBadRequest)
	result := runCommand(t, server.URL, "test-key", "video", "create", "-d", `{"type":"avatar","avatar_id":"a","script":"Hi","voice_id":"v"}`)
	if result.ExitCode == 0 || len(*bodies) != 1 || !strings.Contains(result.Stderr, "resolution_not_allowed") {
		t.Fatalf("exit=%d requests=%d stderr=%s", result.ExitCode, len(*bodies), result.Stderr)
	}
	if _, set := (*bodies)[0]["engine"]; set {
		t.Fatalf("engine added to the request: %v", (*bodies)[0])
	}
}

func TestVideoBatchesCreateKeepsItemsAsWritten(t *testing.T) {
	server := setupTestServer(t, map[string]testHandler{
		"POST /v3/videos/batches": {
			StatusCode: http.StatusOK,
			Body:       `{"data":{"batch_id":"batch-1"}}`,
			ValidateRequest: func(t *testing.T, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(strings.ToLower(string(mustJSON(t, body))), "engine") {
					t.Errorf("batch body changed: %v", body)
				}
			},
		},
	})
	defer server.Close()
	result := runCommand(t, server.URL, "test-key", "video", "batches", "create",
		"-d", `{"videos":[{"type":"avatar","avatar_id":"a","script":"Hi","voice_id":"v"}]}`)
	if result.ExitCode != 0 {
		t.Fatalf("exit=%d stderr=%s", result.ExitCode, result.Stderr)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVideoCreateHelpStatesDefaultEngine(t *testing.T) {
	help := runCommand(t, "http://127.0.0.1:0", "test-key", "video", "create", "--help")
	if help.ExitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %s", help.ExitCode, help.Stderr)
	}
	for _, want := range []string{
		"CLI default (replaces the API default above): when an `avatar` or `image` request names no `engine`, the API renders it on `heygen-avatar-6-turbo`",
		"Set `engine` to choose another",
	} {
		if !strings.Contains(help.Stdout, want) {
			t.Errorf("help is missing %q:\n%s", want, help.Stdout)
		}
	}

	other := runCommand(t, "http://127.0.0.1:0", "test-key", "video", "list", "--help")
	if strings.Contains(other.Stdout, "CLI default") {
		t.Errorf("video list help carries the video create note:\n%s", other.Stdout)
	}
}
