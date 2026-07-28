package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ziyuanhe/edge-tts-api/internal/config"
	"github.com/ziyuanhe/edge-tts-api/internal/edge"
)

type fakeClient struct {
	request edge.Request
}

func (f *fakeClient) Synthesize(_ context.Context, request edge.Request, write func([]byte) error) error {
	f.request = request
	return write([]byte("fake-mp3"))
}

func (f *fakeClient) ListVoices(context.Context) ([]edge.Voice, error) {
	return []edge.Voice{{"ShortName": "zh-CN-XiaoxiaoNeural"}}, nil
}

func newTestServer(t *testing.T) (*Server, *fakeClient) {
	t.Helper()
	store, err := config.Load(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeClient{}
	return New(store, client), client
}

func TestTTSFailsWithoutConfiguredVoice(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/tts", strings.NewReader(`{"text":"hello"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "voice is not configured") {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
}

func TestConfigUpdateAndTTSOverride(t *testing.T) {
	server, client := newTestServer(t)
	update := httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`{"voice":"zh-CN-XiaoxiaoNeural","rate":"+0%","volume":"+0%","pitch":"+0Hz"}`))
	update.Header.Set("Content-Type", "application/json")
	updated := httptest.NewRecorder()
	server.ServeHTTP(updated, update)
	if updated.Code != http.StatusOK {
		t.Fatalf("config update: %d %s", updated.Code, updated.Body.String())
	}

	request := httptest.NewRequest(http.MethodPost, "/api/tts", strings.NewReader(`{"text":"hello","rate":"+20%"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "audio/mpeg" || response.Body.String() != "fake-mp3" {
		t.Fatalf("unexpected TTS response: %d %q %q", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	if client.request.Rate != "+20%" || client.request.Voice != "zh-CN-XiaoxiaoNeural" {
		t.Fatalf("unexpected upstream request: %#v", client.request)
	}
}

func TestVoices(t *testing.T) {
	server, _ := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/voices", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var voices []edge.Voice
	if err := json.Unmarshal(response.Body.Bytes(), &voices); err != nil || len(voices) != 1 {
		t.Fatalf("unexpected voice response: %v %s", err, response.Body.String())
	}
}

func TestUpstreamFailureIsBadGateway(t *testing.T) {
	server, _ := newTestServer(t)
	server.client = failingClient{}
	request := httptest.NewRequest(http.MethodPost, "/api/tts", strings.NewReader(`{"text":"hello","voice":"zh-CN-XiaoxiaoNeural"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("unexpected status: %d", response.Code)
	}
}

type failingClient struct{}

func (failingClient) Synthesize(context.Context, edge.Request, func([]byte) error) error {
	return errors.New("upstream failed")
}
func (failingClient) ListVoices(context.Context) ([]edge.Voice, error) {
	return nil, errors.New("upstream failed")
}
