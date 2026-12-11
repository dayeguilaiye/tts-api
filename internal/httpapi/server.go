// Package httpapi exposes the Edge client as a small HTTP service and embeds
// the operator UI used to configure and test it.
package httpapi

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/ziyuanhe/edge-tts-api/internal/config"
	"github.com/ziyuanhe/edge-tts-api/internal/edge"
)

//go:embed web/*
var webFiles embed.FS

type ttsClient interface {
	Synthesize(context.Context, edge.Request, func([]byte) error) error
	ListVoices(context.Context) ([]edge.Voice, error)
}

type Server struct {
	store  *config.Store
	client ttsClient
	mux    *http.ServeMux
}

func New(store *config.Store, client ttsClient) *Server {
	s := &Server{store: store, client: client, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /api/config", s.handleGetConfig)
	s.mux.HandleFunc("PUT /api/config", s.handlePutConfig)
	s.mux.HandleFunc("GET /api/voices", s.handleVoices)
	s.mux.HandleFunc("POST /api/tts", s.handleTTS)

	webRoot, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(fmt.Sprintf("open embedded web files: %v", err))
	}
	s.mux.Handle("GET /", http.FileServer(http.FS(webRoot)))
	return s
}

func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	s.mux.ServeHTTP(writer, request)
}

func (s *Server) handleHealth(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleGetConfig(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, s.store.Get())
}

func (s *Server) handlePutConfig(writer http.ResponseWriter, request *http.Request) {
	var next config.Config
	if err := decodeJSON(request, &next); err != nil {
		writeError(writer, http.StatusBadRequest, err)
		return
	}
	updated, err := s.store.Update(next)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err)
		return
	}
	writeJSON(writer, http.StatusOK, updated)
}

func (s *Server) handleVoices(writer http.ResponseWriter, request *http.Request) {
	voices, err := s.client.ListVoices(request.Context())
	if err != nil {
		slog.Warn("list voices failed", "err", err)
		writeError(writer, http.StatusBadGateway, err)
		return
	}
	writeJSON(writer, http.StatusOK, voices)
}

type ttsInput struct {
	Text   *string `json:"text"`
	Voice  *string `json:"voice"`
	Rate   *string `json:"rate"`
	Volume *string `json:"volume"`
	Pitch  *string `json:"pitch"`
}

func (s *Server) handleTTS(writer http.ResponseWriter, request *http.Request) {
	requestID := newRequestID()
	started := time.Now()
	status, textBytes, audioBytes := http.StatusOK, 0, 0
	var failure error
	defer func() {
		attrs := []any{"req", requestID, "status", status, "text_bytes", textBytes,
			"audio_bytes", audioBytes, "duration_ms", time.Since(started).Milliseconds()}
		if failure != nil {
			slog.Warn("tts request failed", append(attrs, "err", failure)...)
			return
		}
		slog.Info("tts request", attrs...)
	}()
	fail := func(code int, err error) {
		status, failure = code, err
		writeError(writer, code, err)
	}

	input, err := decodeTTSInput(request)
	if err != nil {
		fail(http.StatusBadRequest, err)
		return
	}
	if input.Text != nil {
		textBytes = len(*input.Text)
	}
	active := s.store.Get()
	if input.Voice != nil {
		active.Voice = strings.TrimSpace(*input.Voice)
	}
	if input.Rate != nil {
		active.Rate = strings.TrimSpace(*input.Rate)
	}
	if input.Volume != nil {
		active.Volume = strings.TrimSpace(*input.Volume)
	}
	if input.Pitch != nil {
		active.Pitch = strings.TrimSpace(*input.Pitch)
	}
	if err := config.ValidateProsody(active); err != nil {
		fail(http.StatusBadRequest, err)
		return
	}
	if active.Voice == "" {
		fail(http.StatusBadRequest, errors.New("voice is not configured; set it through PUT /api/config or provide voice in this request"))
		return
	}
	if input.Text == nil || strings.TrimSpace(*input.Text) == "" {
		fail(http.StatusBadRequest, errors.New("text must not be empty"))
		return
	}

	wroteHeader := false
	err = s.client.Synthesize(request.Context(), edge.Request{
		ID: requestID, Text: *input.Text, Voice: active.Voice, Rate: active.Rate, Volume: active.Volume, Pitch: active.Pitch,
	}, func(audio []byte) error {
		if !wroteHeader {
			wroteHeader = true
			writer.Header().Set("Content-Type", "audio/mpeg")
			writer.Header().Set("Cache-Control", "no-store")
			writer.WriteHeader(http.StatusOK)
		}
		n, err := writer.Write(audio)
		audioBytes += n
		if err != nil {
			return err
		}
		if flusher, ok := writer.(http.Flusher); ok {
			flusher.Flush()
		}
		return nil
	})
	switch {
	case err == nil:
	case wroteHeader:
		// Headers are gone; the caller sees a truncated body.
		failure = fmt.Errorf("after partial audio: %w", err)
	case request.Context().Err() != nil:
		status, failure = 499, err // client closed the request; nobody reads a reply
	default:
		fail(http.StatusBadGateway, err)
	}
}

func newRequestID() string {
	data := make([]byte, 4)
	_, _ = rand.Read(data)
	return hex.EncodeToString(data)
}

func decodeTTSInput(request *http.Request) (ttsInput, error) {
	var input ttsInput
	if strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
		if err := decodeJSON(request, &input); err != nil {
			return input, err
		}
		return input, nil
	}
	if err := request.ParseForm(); err != nil {
		return input, fmt.Errorf("parse form: %w", err)
	}
	input.Text = optionalFormValue(request, "text")
	input.Voice = optionalFormValue(request, "voice")
	input.Rate = optionalFormValue(request, "rate")
	input.Volume = optionalFormValue(request, "volume")
	input.Pitch = optionalFormValue(request, "pitch")
	return input, nil
}

func optionalFormValue(request *http.Request, key string) *string {
	values, exists := request.Form[key]
	if !exists || len(values) == 0 {
		return nil
	}
	return &values[0]
}

func decodeJSON(request *http.Request, destination any) error {
	decoder := json.NewDecoder(io.LimitReader(request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func writeError(writer http.ResponseWriter, status int, err error) {
	writeJSON(writer, status, map[string]string{"error": err.Error()})
}

// DefaultHTTPServer has conservative server-side timeouts while allowing a
// long TTS response body to remain open.
func DefaultHTTPServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}
