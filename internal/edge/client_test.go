package edge

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

func TestWebSocketURLUsesEdgeSynthesisEndpoint(t *testing.T) {
	endpoint, err := url.Parse(websocketURL(synthesisURL, "ABC"))
	if err != nil {
		t.Fatalf("parse Edge synthesis URL: %v", err)
	}
	if endpoint.Scheme != "wss" || endpoint.Host != "api.msedgeservices.com" || endpoint.Path != "/tts/cognitiveservices/websocket/v1" {
		t.Errorf("unexpected Edge synthesis endpoint: %s://%s%s", endpoint.Scheme, endpoint.Host, endpoint.Path)
	}
	if endpoint.Query().Get("ConnectionId") != "ABC" {
		t.Error("missing connection ID in the synthesis query")
	}
	if endpoint.Query().Get("Ocp-Apim-Subscription-Key") != trustedClientToken {
		t.Error("missing Edge client token in the synthesis query")
	}
}

func TestSecMSGECIsStableWithinFiveMinuteWindow(t *testing.T) {
	base := mustTime(t, "2026-07-28T10:00:01Z")
	if got, want := secMSGEC(base), secMSGEC(base.Add(4*60*1000*1000*1000)); got != want {
		t.Fatal("token changed within a five-minute window")
	}
	if secMSGEC(base) == secMSGEC(base.Add(5*60*1000*1000*1000)) {
		t.Fatal("token did not change at the next five-minute window")
	}
}

func TestNormalizeVoice(t *testing.T) {
	if got, want := normalizeVoice("zh-CN-liaoning-XiaobeiNeural"), "Microsoft Server Speech Text to Speech Voice (zh-CN-liaoning, XiaobeiNeural)"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSplitFrame(t *testing.T) {
	header, body := splitFrame(websocket.MessageBinary, []byte("\x00\x0cPath:audio\r\n\x01\x02"))
	if headerValue(header, "path") != "audio" || string(body) != "\x01\x02" {
		t.Fatalf("unexpected binary frame: %q %v", header, body)
	}
	header, _ = splitFrame(websocket.MessageText, []byte("X-RequestId:ab\r\nPath:turn.end\r\n\r\n{}"))
	if headerValue(header, "X-RequestId") != "ab" || headerValue(header, "Path") != "turn.end" {
		t.Fatalf("unexpected text frame header: %q", header)
	}
}

func TestSplitTextKeepsUTF8AndEntitiesIntact(t *testing.T) {
	chunks := splitText(strings.Repeat("你&好 ", 2000), 4096)
	if len(chunks) < 2 {
		t.Fatal("text was not split")
	}
	for _, chunk := range chunks {
		if len(chunk) > 4096 || !strings.Contains(chunk, "&amp;") {
			t.Fatalf("invalid chunk: length=%d", len(chunk))
		}
	}
}

func mustTime(t *testing.T, value string) (parsedTime time.Time) {
	t.Helper()
	parsedTime, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsedTime
}
