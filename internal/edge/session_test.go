package edge

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

// fakeEdge speaks just enough of the Edge protocol to exercise connection
// reuse and retries.
type fakeEdge struct {
	rejectStatus    int   // handshake status for rejected attempts
	rejectFirst     int32 // number of handshakes to reject
	closeAfterTurns int   // close each connection after this many turns; 0 = never
	strayFrame      bool  // send audio of another request before the real one

	handshakes atomic.Int32
}

func (f *fakeEdge) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if n := f.handshakes.Add(1); n <= f.rejectFirst {
		writer.WriteHeader(f.rejectStatus)
		return
	}
	conn, err := websocket.Accept(writer, request, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := request.Context()
	turns := 0
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		header, _ := splitFrame(websocket.MessageText, data)
		if headerValue(header, "Path") != "ssml" {
			continue
		}
		id := headerValue(header, "X-RequestId")
		if f.strayFrame {
			conn.Write(ctx, websocket.MessageBinary, binaryFrame("OTHER", "stray"))
		}
		conn.Write(ctx, websocket.MessageText, []byte("X-RequestId:"+id+"\r\nPath:turn.start\r\n\r\n{}"))
		conn.Write(ctx, websocket.MessageBinary, binaryFrame(id, "mp3"))
		conn.Write(ctx, websocket.MessageBinary, binaryFrame(id, ""))
		conn.Write(ctx, websocket.MessageText, []byte("X-RequestId:"+id+"\r\nPath:turn.end\r\n\r\n{}"))
		turns++
		if f.closeAfterTurns > 0 && turns >= f.closeAfterTurns {
			conn.Close(websocket.StatusNormalClosure, "bye")
			return
		}
	}
}

func binaryFrame(requestID, payload string) []byte {
	header := "X-RequestId:" + requestID + "\r\nPath:audio\r\n"
	return append([]byte{byte(len(header) >> 8), byte(len(header))}, header+payload...)
}

type recordedBackoff struct {
	mu     sync.Mutex
	errors []*TurnError
}

func (r *recordedBackoff) delay(_ int, err *TurnError) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, err)
	return 0
}

func startFake(t *testing.T, fake *fakeEdge) (*Client, *recordedBackoff) {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	backoff := &recordedBackoff{}
	return newClient("ws"+strings.TrimPrefix(server.URL, "http"), backoff.delay), backoff
}

func speak(t *testing.T, client *Client) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var audio strings.Builder
	err := client.Synthesize(ctx, Request{Text: "你好", Voice: "zh-CN-XiaoxiaoNeural", Rate: "+0%", Volume: "+0%", Pitch: "+0Hz"},
		func(data []byte) error { audio.Write(data); return nil })
	return audio.String(), err
}

func TestSynthesizeReusesConnection(t *testing.T) {
	fake := &fakeEdge{}
	client, _ := startFake(t, fake)
	for range 3 {
		if audio, err := speak(t, client); err != nil || audio != "mp3" {
			t.Fatalf("got %q, %v", audio, err)
		}
	}
	if got := fake.handshakes.Load(); got != 1 {
		t.Fatalf("handshakes = %d, want 1", got)
	}
}

func TestSynthesizeRetriesRateLimitedHandshake(t *testing.T) {
	fake := &fakeEdge{rejectStatus: http.StatusTooManyRequests, rejectFirst: 3}
	client, backoff := startFake(t, fake)
	if audio, err := speak(t, client); err != nil || audio != "mp3" {
		t.Fatalf("got %q, %v", audio, err)
	}
	if len(backoff.errors) != 3 || backoff.errors[0].StatusCode != http.StatusTooManyRequests {
		t.Fatalf("unexpected retries: %+v", backoff.errors)
	}
}

func TestSynthesizeReconnectsAfterEdgeClosesConnection(t *testing.T) {
	fake := &fakeEdge{closeAfterTurns: 1}
	client, backoff := startFake(t, fake)
	for range 2 {
		if audio, err := speak(t, client); err != nil || audio != "mp3" {
			t.Fatalf("got %q, %v", audio, err)
		}
	}
	if got := fake.handshakes.Load(); got != 2 {
		t.Fatalf("handshakes = %d, want 2", got)
	}
	if len(backoff.errors) != 1 || !backoff.errors[0].Reused {
		t.Fatalf("expected one retry on the reused connection: %+v", backoff.errors)
	}
}

func TestSynthesizeIgnoresFramesOfOtherRequests(t *testing.T) {
	client, _ := startFake(t, &fakeEdge{strayFrame: true})
	if audio, err := speak(t, client); err != nil || audio != "mp3" {
		t.Fatalf("got %q, %v", audio, err)
	}
}

func TestSynthesizeStopsRetryingForbiddenHandshake(t *testing.T) {
	fake := &fakeEdge{rejectStatus: http.StatusForbidden, rejectFirst: 100}
	client, _ := startFake(t, fake)
	_, err := speak(t, client)
	var turnErr *TurnError
	if !errors.As(err, &turnErr) || turnErr.StatusCode != http.StatusForbidden {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := fake.handshakes.Load(); got != 2 {
		t.Fatalf("handshakes = %d, want 2", got)
	}
}

func TestDefaultBackoff(t *testing.T) {
	if d := defaultBackoff(1, &TurnError{Stage: "receive", Reused: true}); d != 0 {
		t.Fatalf("stale connection should redial at once, got %v", d)
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		d := defaultBackoff(attempt, &TurnError{Stage: "handshake", StatusCode: http.StatusTooManyRequests})
		if d < 750*time.Millisecond || d > maxBackoff*5/4 {
			t.Fatalf("attempt %d: backoff %v out of range", attempt, d)
		}
	}
}
