package edge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"nhooyr.io/websocket"
)

// Edge rate-limits new WebSocket handshakes per client IP (HTTP 429 with no
// Retry-After), but accepts many SSML turns on one connection. The client
// therefore keeps a single connection open, serializes turns on it, and only
// handshakes again when the connection is lost or retired.
const (
	dialTimeout       = 15 * time.Second
	firstFrameTimeout = 10 * time.Second // SSML sent -> first reply (turn.start arrives within ~0.5s)
	frameIdleTimeout  = 20 * time.Second // between frames once a turn is under way
	maxSessionIdle    = 90 * time.Second // retire before middleboxes silently drop an idle socket
	maxSessionAge     = 10 * time.Minute
	maxAttempts       = 10 // per chunk; a reading user prefers a late paragraph to a skipped one
	maxBackoff        = 5 * time.Second
	readLimit         = 1 << 20
)

type session struct {
	conn     *websocket.Conn
	id       string
	opened   time.Time
	lastUsed time.Time
	turns    int
}

// TurnError describes a failed synthesis attempt for logging and retry
// decisions. Stage is "handshake", "send" or "receive".
type TurnError struct {
	Stage      string
	StatusCode int  // upstream HTTP status of a failed handshake, otherwise 0
	Reused     bool // the connection had already served earlier turns
	Err        error
}

func (e *TurnError) Error() string { return "Edge TTS " + e.Stage + ": " + e.Err.Error() }
func (e *TurnError) Unwrap() error { return e.Err }

func (e *TurnError) retryable(attempt int) bool {
	// A different 4xx (for example 403 after a protocol change) will not fix
	// itself, so allow only one more try for a transient misfire.
	if e.StatusCode >= 400 && e.StatusCode < 500 && e.StatusCode != http.StatusTooManyRequests {
		return attempt < 2
	}
	return true
}

func defaultBackoff(attempt int, err *TurnError) time.Duration {
	// A reused connection that failed before producing audio was most likely
	// closed by Edge while idle; a fresh one usually works at once.
	if attempt == 1 && err.Reused && err.Stage != "handshake" {
		return 0
	}
	base := 500 * time.Millisecond
	if err.StatusCode == http.StatusTooManyRequests {
		// Measured: a 429 penalty usually clears within a few seconds.
		base = time.Second
	}
	delay := min(base<<(attempt-1), maxBackoff)
	jitter := time.Duration(rand.Int64N(int64(delay)/2+1)) - delay/4
	return delay + jitter
}

// synthesizeChunk returns the complete audio of one chunk. Buffering a chunk
// (at most a few MB) lets any failure be retried without duplicated audio.
func (c *Client) synthesizeChunk(ctx context.Context, request Request, text string) ([]byte, error) {
	log := slog.With("req", request.ID)
	retriedEmpty := false
	for attempt := 1; ; attempt++ {
		audio, err := c.turn(ctx, request, text)
		if err == nil {
			if len(audio) > 0 || retriedEmpty {
				return audio, nil
			}
			// Text without speakable content legitimately yields no audio;
			// one more try rules out a transient empty turn.
			retriedEmpty = true
			log.Warn("edge returned no audio; retrying once", "text_bytes", len(text))
			continue
		}
		if ctx.Err() != nil {
			return nil, err
		}
		var turnErr *TurnError
		if !errors.As(err, &turnErr) || attempt >= maxAttempts || !turnErr.retryable(attempt) {
			log.Error("edge synthesis gave up", "attempt", attempt, "err", err)
			return nil, err
		}
		delay := c.backoff(attempt, turnErr)
		log.Warn("edge turn failed; retrying",
			"attempt", attempt, "stage", turnErr.Stage, "upstream_status", turnErr.StatusCode,
			"reused", turnErr.Reused, "delay_ms", delay.Milliseconds(), "err", turnErr.Err)
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// turn runs one SSML request on the shared connection.
func (c *Client) turn(ctx context.Context, request Request, text string) ([]byte, error) {
	select {
	case c.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.lock }()

	s, err := c.currentSession(ctx, request.ID)
	if err != nil {
		return nil, err
	}
	reused := s.turns > 0
	started := time.Now()
	audio, firstAudio, err := s.speak(ctx, ssmlMessage(text, request))
	if err != nil {
		err.Reused = reused
		c.dropSession(request.ID, "turn failed")
		return nil, err
	}
	s.turns++
	s.lastUsed = time.Now()
	slog.Info("edge turn",
		"req", request.ID, "conn", s.id, "turn", s.turns, "text_bytes", len(text), "audio_bytes", len(audio),
		"first_audio_ms", firstAudio.Milliseconds(), "total_ms", time.Since(started).Milliseconds())
	return audio, nil
}

// currentSession returns the open connection or dials a new one. The caller
// must hold c.lock.
func (c *Client) currentSession(ctx context.Context, requestID string) (*session, *TurnError) {
	if s := c.session; s != nil {
		switch {
		case time.Since(s.lastUsed) > maxSessionIdle:
			c.retireSession(requestID, "idle")
		case time.Since(s.opened) > maxSessionAge:
			c.retireSession(requestID, "age")
		default:
			return s, nil
		}
	}

	id := randomHex(16)
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	started := time.Now()
	conn, response, err := websocket.Dial(dialCtx, websocketURL(c.endpoint, id), &websocket.DialOptions{
		HTTPHeader:      edgeHeaders(),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		slog.Warn("edge handshake failed", "req", requestID, "upstream_status", status,
			"dial_ms", time.Since(started).Milliseconds(), "err", err)
		return nil, &TurnError{Stage: "handshake", StatusCode: status, Err: err}
	}
	conn.SetReadLimit(readLimit)
	if err := conn.Write(dialCtx, websocket.MessageText, []byte(speechConfig())); err != nil {
		conn.CloseNow()
		return nil, &TurnError{Stage: "handshake", Err: fmt.Errorf("send speech config: %w", err)}
	}
	now := time.Now()
	c.session = &session{conn: conn, id: id[:8], opened: now, lastUsed: now}
	slog.Info("edge connection opened", "req", requestID, "conn", c.session.id,
		"dial_ms", now.Sub(started).Milliseconds())
	return c.session, nil
}

// dropSession discards a connection in an unknown state.
func (c *Client) dropSession(requestID, reason string) {
	if s := c.session; s != nil {
		s.conn.CloseNow()
		c.logClosed(requestID, s, reason)
		c.session = nil
	}
}

// retireSession closes a healthy connection without blocking the next turn.
func (c *Client) retireSession(requestID, reason string) {
	if s := c.session; s != nil {
		go s.conn.Close(websocket.StatusNormalClosure, "done")
		c.logClosed(requestID, s, reason)
		c.session = nil
	}
}

func (c *Client) logClosed(requestID string, s *session, reason string) {
	slog.Info("edge connection closed", "req", requestID, "conn", s.id, "reason", reason,
		"turns", s.turns, "age_s", int(time.Since(s.opened).Seconds()))
}

// speak sends one SSML message and collects its audio until turn.end. Frames
// of any other request ID are ignored, so a stale frame cannot leak into the
// next paragraph.
func (s *session) speak(ctx context.Context, message string) ([]byte, time.Duration, *TurnError) {
	requestID := headerValue(message, "X-RequestId")
	started := time.Now()
	writeCtx, cancel := context.WithTimeout(ctx, frameIdleTimeout)
	err := s.conn.Write(writeCtx, websocket.MessageText, []byte(message))
	cancel()
	if err != nil {
		return nil, 0, &TurnError{Stage: "send", Err: err}
	}

	var audio bytes.Buffer
	var firstAudio time.Duration
	timeout := firstFrameTimeout
	for {
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		messageType, data, err := s.conn.Read(readCtx)
		cancel()
		if err != nil {
			if status := websocket.CloseStatus(err); status != -1 {
				err = fmt.Errorf("Edge closed the connection (%d) after %d audio bytes: %w", status, audio.Len(), err)
			}
			return nil, 0, &TurnError{Stage: "receive", Err: err}
		}
		timeout = frameIdleTimeout

		header, body := splitFrame(messageType, data)
		if id := headerValue(header, "X-RequestId"); id != "" && !strings.EqualFold(id, requestID) {
			continue
		}
		path := headerValue(header, "Path")
		switch {
		case messageType == websocket.MessageText && path == "turn.end":
			return audio.Bytes(), firstAudio, nil
		case messageType == websocket.MessageBinary && (path == "" || path == "audio") && len(body) > 0:
			if audio.Len() == 0 {
				firstAudio = time.Since(started)
			}
			audio.Write(body)
		}
	}
}

// splitFrame separates Edge's header block from the payload.
func splitFrame(messageType websocket.MessageType, data []byte) (string, []byte) {
	if messageType == websocket.MessageBinary {
		if len(data) < 2 {
			return "", nil
		}
		end := min((int(data[0])<<8|int(data[1]))+2, len(data))
		return string(data[2:end]), data[end:]
	}
	header, body, _ := strings.Cut(string(data), "\r\n\r\n")
	return header, []byte(body)
}

func headerValue(header, key string) string {
	for line := range strings.SplitSeq(header, "\r\n") {
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, key) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
