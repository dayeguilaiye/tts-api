// Package edge implements the small subset of the Edge Read Aloud protocol
// needed by this service. The protocol is private and may need maintenance if
// Microsoft changes Edge's web client.
package edge

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"nhooyr.io/websocket"
)

const (
	trustedClientToken = "6A5AA1D4EAFF4E9FB37E23D68491D6F4"
	chromiumVersion    = "143.0.3650.75"
	voicesURL          = "https://speech.platform.bing.com/consumer/speech/synthesize/readaloud/voices/list"
	synthesisURL       = "wss://api.msedgeservices.com/tts/cognitiveservices/websocket/v1"
	maxTextBytes       = 4096
)

var (
	shortVoicePattern = regexp.MustCompile(`^([a-z]{2,})-([A-Z]{2,})-(.+Neural)$`)
	ErrNoAudio        = errors.New("Edge did not return audio")
)

type Request struct {
	Text   string
	Voice  string
	Rate   string
	Volume string
	Pitch  string
}

// Voice is deliberately an unstructured map because Edge returns additional
// voice fields over time. The API forwards the currently returned data.
type Voice map[string]any

type Client struct {
	httpClient *http.Client
}

func NewClient() *Client {
	return &Client{httpClient: &http.Client{Timeout: 30 * time.Second}}
}

// Synthesize calls write for every MP3 payload received. It never buffers the
// whole audio file, allowing an HTTP handler to stream it to its caller.
func (c *Client) Synthesize(ctx context.Context, request Request, write func([]byte) error) error {
	if strings.TrimSpace(request.Text) == "" {
		return errors.New("text must not be empty")
	}
	if strings.TrimSpace(request.Voice) == "" {
		return errors.New("voice is not configured")
	}

	chunks := splitText(request.Text, maxTextBytes)
	if len(chunks) == 0 {
		return errors.New("text must not be empty")
	}
	anyAudio := false
	for _, text := range chunks {
		received, err := c.synthesizeChunk(ctx, request, text, write)
		if err != nil {
			return err
		}
		anyAudio = anyAudio || received
	}
	if !anyAudio {
		return ErrNoAudio
	}
	return nil
}

func (c *Client) synthesizeChunk(ctx context.Context, request Request, text string, write func([]byte) error) (bool, error) {
	wsURL := websocketURL()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:      edgeHeaders(),
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return false, fmt.Errorf("connect to Edge TTS: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	if err := conn.Write(ctx, websocket.MessageText, []byte(speechConfig())); err != nil {
		return false, fmt.Errorf("send speech config: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(ssmlMessage(text, request))); err != nil {
		return false, fmt.Errorf("send SSML: %w", err)
	}

	audioReceived := false
	for {
		messageType, reader, err := conn.Reader(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != -1 {
				break
			}
			return audioReceived, fmt.Errorf("read Edge response: %w", err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return audioReceived, fmt.Errorf("read Edge frame: %w", err)
		}

		switch messageType {
		case websocket.MessageText:
			if strings.Contains(string(data), "Path:turn.end") {
				return audioReceived, nil
			}
		case websocket.MessageBinary:
			audio, ok := binaryAudio(data)
			if !ok {
				continue // Edge sends a final empty binary frame.
			}
			audioReceived = true
			if err := write(audio); err != nil {
				return audioReceived, err
			}
		}
	}
	return audioReceived, nil
}

// ListVoices always reads Edge's current voice list; callers intentionally do
// not receive a cached result.
func (c *Client) ListVoices(ctx context.Context) ([]Voice, error) {
	query := url.Values{}
	query.Set("trustedclienttoken", trustedClientToken)
	query.Set("Sec-MS-GEC", secMSGEC(time.Now()))
	query.Set("Sec-MS-GEC-Version", "1-"+chromiumVersion)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, voicesURL+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	for key, values := range edgeHeaders() {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query Edge voices: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("query Edge voices: upstream returned %s", resp.Status)
	}

	var voices []Voice
	if err := json.NewDecoder(resp.Body).Decode(&voices); err != nil {
		return nil, fmt.Errorf("decode Edge voices: %w", err)
	}
	return voices, nil
}

func websocketURL() string {
	query := url.Values{}
	query.Set("Ocp-Apim-Subscription-Key", trustedClientToken)
	query.Set("ConnectionId", randomHex(16))
	query.Set("Sec-MS-GEC", secMSGEC(time.Now()))
	query.Set("Sec-MS-GEC-Version", "1-"+chromiumVersion)
	return synthesisURL + "?" + query.Encode()
}

func edgeHeaders() http.Header {
	major := strings.SplitN(chromiumVersion, ".", 2)[0]
	headers := make(http.Header)
	headers.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/"+major+".0.0.0 Safari/537.36 Edg/"+major+".0.0.0")
	headers.Set("Accept-Language", "en-US,en;q=0.9")
	headers.Set("Pragma", "no-cache")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Origin", "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold")
	headers.Set("Cookie", "muid="+randomHex(16)+";")
	return headers
}

func secMSGEC(now time.Time) string {
	const windowsEpochSeconds = int64(11644473600)
	ticks := now.UTC().Unix() + windowsEpochSeconds
	ticks = (ticks / 300) * 300 * 10_000_000
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d%s", ticks, trustedClientToken)))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func randomHex(bytes int) string {
	data := make([]byte, bytes)
	if _, err := rand.Read(data); err != nil {
		// A UUID/MUID is only an opaque correlation value. Time remains a safe
		// fallback in the extremely unusual event that system randomness fails.
		return fmt.Sprintf("%032X", time.Now().UnixNano())
	}
	return strings.ToUpper(hex.EncodeToString(data))
}

func speechConfig() string {
	return "X-Timestamp:" + edgeTimestamp(time.Now()) + "\r\n" +
		"Content-Type:application/json; charset=utf-8\r\n" +
		"Path:speech.config\r\n\r\n" +
		`{"context":{"synthesis":{"audio":{"metadataoptions":{"sentenceBoundaryEnabled":"false","wordBoundaryEnabled":"false"},"outputFormat":"audio-24khz-48kbitrate-mono-mp3"}}}}` + "\r\n"
}

func ssmlMessage(text string, request Request) string {
	ssml := "<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='en-US'>" +
		"<voice name='" + html.EscapeString(normalizeVoice(request.Voice)) + "'>" +
		"<prosody pitch='" + html.EscapeString(request.Pitch) + "' rate='" + html.EscapeString(request.Rate) + "' volume='" + html.EscapeString(request.Volume) + "'>" +
		text + "</prosody></voice></speak>"
	return "X-RequestId:" + randomHex(16) + "\r\n" +
		"Content-Type:application/ssml+xml\r\n" +
		"X-Timestamp:" + edgeTimestamp(time.Now()) + "Z\r\n" +
		"Path:ssml\r\n\r\n" + ssml
}

func edgeTimestamp(now time.Time) string {
	return now.UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
}

func normalizeVoice(voice string) string {
	match := shortVoicePattern.FindStringSubmatch(voice)
	if match == nil {
		return voice
	}
	region, name := match[2], match[3]
	if index := strings.IndexByte(name, '-'); index >= 0 {
		region += "-" + name[:index]
		name = name[index+1:]
	}
	return "Microsoft Server Speech Text to Speech Voice (" + match[1] + "-" + region + ", " + name + ")"
}

func binaryAudio(message []byte) ([]byte, bool) {
	if len(message) < 2 {
		return nil, false
	}
	headerLength := int(message[0])<<8 | int(message[1])
	start := headerLength + 2
	if start >= len(message) {
		return nil, false
	}
	return message[start:], true
}

func splitText(text string, limit int) []string {
	escaped := html.EscapeString(cleanText(text))
	var chunks []string
	for len(escaped) > limit {
		cut := strings.LastIndexAny(escaped[:limit], "\n ")
		if cut <= 0 {
			cut = safeUTF8Cut(escaped, limit)
		}
		cut = avoidEntityCut(escaped, cut)
		if cut <= 0 {
			cut = safeUTF8Cut(escaped, limit)
		}
		if cut <= 0 {
			break
		}
		if part := strings.TrimSpace(escaped[:cut]); part != "" {
			chunks = append(chunks, part)
		}
		escaped = escaped[cut:]
	}
	if remaining := strings.TrimSpace(escaped); remaining != "" {
		chunks = append(chunks, remaining)
	}
	return chunks
}

func safeUTF8Cut(text string, limit int) int {
	if limit > len(text) {
		return len(text)
	}
	for cut := limit; cut > 0; cut-- {
		if utf8.ValidString(text[:cut]) {
			return cut
		}
	}
	return 0
}

func avoidEntityCut(text string, cut int) int {
	if cut <= 0 {
		return cut
	}
	before := text[:cut]
	amp := strings.LastIndexByte(before, '&')
	if amp >= 0 && !strings.Contains(before[amp:], ";") {
		return amp
	}
	return cut
}

func cleanText(text string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 0 && r <= 8) || (r >= 11 && r <= 12) || (r >= 14 && r <= 31) {
			return ' '
		}
		return r
	}, text)
}
