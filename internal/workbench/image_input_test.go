package workbench

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
)

func testPNG(t *testing.T) string {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(data.Bytes())
}

func testPNGWithMetadata(t *testing.T) []byte {
	t.Helper()
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	payload := []byte("Language\x00zh-CN\x00GPSLatitude=31.23")
	chunk := make([]byte, 8+len(payload)+4)
	binary.BigEndian.PutUint32(chunk[:4], uint32(len(payload)))
	copy(chunk[4:8], "tEXt")
	copy(chunk[8:8+len(payload)], payload)
	binary.BigEndian.PutUint32(chunk[8+len(payload):], crc32.ChecksumIEEE(chunk[4:8+len(payload)]))
	out := append([]byte{}, raw[:len(raw)-12]...)
	out = append(out, chunk...)
	out = append(out, raw[len(raw)-12:]...)
	return out
}

func TestInputImageValidation(t *testing.T) {
	valid := testPNG(t)
	if _, err := decodeInputImage(valid); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"", "!", base64.StdEncoding.EncodeToString([]byte("not PNG")), valid[:len(valid)-16], strings.Repeat("A", base64.StdEncoding.EncodedLen(maxImageBytes)+4)} {
		if _, err := decodeInputImage(input); err == nil {
			t.Fatal("invalid image accepted")
		}
	}
	oversized, _ := base64.StdEncoding.DecodeString(valid)
	binary.BigEndian.PutUint32(oversized[16:20], 40_000_001)
	binary.BigEndian.PutUint32(oversized[29:33], crc32.ChecksumIEEE(oversized[12:29]))
	if _, err := decodeInputImage(base64.StdEncoding.EncodeToString(oversized)); err == nil {
		t.Fatal("oversized dimensions accepted")
	}
}

func TestInputImageRemovesMetadata(t *testing.T) {
	original := testPNGWithMetadata(t)
	cleaned, err := decodeInputImage(base64.StdEncoding.EncodeToString(original))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cleaned, []byte("GPSLatitude")) || bytes.Contains(cleaned, []byte("zh-CN")) {
		t.Fatal("image metadata survived")
	}
	if _, err := png.Decode(bytes.NewReader(cleaned)); err != nil {
		t.Fatal("cleaned PNG is invalid", err)
	}
}

// The built-in editor's terminal cannot read a pasted image from a
// clipboard (#1834). It receives the quoted path of the saved image, as a
// workbench terminal does; any other field keeps the guest image paste. The
// terminal is the one bound when the paste started, never one focused later.
func TestImageInputEditorTerminalReceivesSavedPath(t *testing.T) {
	const field = "cccccccccccccccccccccccccccccccc"
	const handle = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const saved = "/home/cage/.local/share/workbench/attachments/image-1.png"
	for _, tc := range []struct {
		name                    string
		atStart, atImage, bound bool
		switched                bool
		status, saves           int
		calls                   string
	}{
		{"terminal bound at start", true, true, true, false, 200, 1, "/ime /editor-terminal/paste"},
		{"bound terminal lost its focus", true, true, true, true, 409, 1, "/ime /editor-terminal/paste"},
		{"ordinary field keeps its binding", false, true, true, false, 200, 0, "/ime /paste-image"},
		{"caller without a binding", false, true, false, false, 200, 1, "/ime /editor-terminal/check /editor-terminal/paste"},
		{"ordinary field without a binding", false, false, false, false, 200, 0, "/ime /editor-terminal/check /paste-image"},
	} {
		s := testServer(t)
		s.ready = true
		s.credentials.Token = "guest-test-token"
		var calls []string
		var pasted map[string]any
		focused := tc.atStart
		s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			reply, status, call := `{"ok":true}`, 200, r.URL.Path
			switch r.URL.Path {
			case "/ime":
				reply = `{"available":true,"context":"` + field + `"}`
			case "/editor-terminal":
				if input["id"] != "tab-1" || input["context"] != field {
					t.Fatal("terminal check left the bound field", input)
				}
				call += "/" + input["mode"].(string)
				if input["mode"] == "check" && focused {
					reply = `{"terminal":"` + handle + `"}`
				} else if input["mode"] == "check" {
					reply = `{"terminal":""}`
				} else if tc.switched || input["terminal"] != handle {
					// Another xterm can share the IME context; the guest
					// refuses a handle that is not its checked terminal.
					reply, status = `{"error":"Input target changed"}`, 400
				} else {
					pasted = input
				}
			case "/paste-image":
			default:
				t.Fatal("unexpected guest request", r.URL.Path)
			}
			calls = append(calls, call)
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply))}, nil
		}))
		saves := 0
		s.guestImageRun = func(_ context.Context, script string, data []byte) ([]byte, error) {
			saves++
			if !strings.Contains(script, "sudo -H -u cage /usr/local/libexec/image-input save") {
				t.Fatal("image was not saved for the terminal user", script)
			}
			if _, err := png.Decode(bytes.NewReader(data)); err != nil {
				t.Fatal("saved image is not the pasted PNG", err)
			}
			return []byte(`{"path":"` + saved + `"}`), nil
		}

		image := `{"target":"browser","id":"tab-1","context":"` + field + `","png":"` + testPNG(t) + `"`
		if tc.bound {
			start := request(s, "POST", "/api/input/paste/start", s.origin, `{"target":"browser","id":"tab-1","terminal":true}`, true)
			var binding struct {
				Context  string  `json:"context"`
				Terminal *string `json:"terminal"`
			}
			want := ""
			if tc.atStart {
				want = handle
			}
			if start.Code != 200 || json.Unmarshal(start.Body.Bytes(), &binding) != nil || binding.Context != field || binding.Terminal == nil || *binding.Terminal != want {
				t.Fatal(tc.name, start.Code, start.Body.String())
			}
			image += `,"handle":"` + *binding.Terminal + `"`
		}
		focused, calls = tc.atImage, nil
		w := request(s, "POST", "/api/input/image", s.origin, image+"}", true)
		if w.Code != tc.status || strings.Join(calls, " ") != tc.calls || saves != tc.saves {
			t.Fatal(tc.name, w.Code, w.Body.String(), calls, saves)
		}
		if tc.status == 200 && tc.saves == 1 && (pasted["terminal"] != handle || pasted["text"] != "'"+saved+"' ") {
			t.Fatal(tc.name, "terminal received the wrong text", pasted)
		}
	}
	// A paste start that does not ask about a terminal does not probe for one.
	s := testServer(t)
	s.ready = true
	var calls []string
	s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Path)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"available":true,"context":"` + field + `"}`))}, nil
	}))
	if w := request(s, "POST", "/api/input/paste/start", s.origin, `{"target":"browser","id":"tab-1"}`, true); w.Code != 200 || strings.Join(calls, " ") != "/ime" || strings.Contains(w.Body.String(), "terminal") {
		t.Fatal("ordinary paste start probed the terminal", calls, w.Body.String())
	}
}

func TestImageInputAuthenticationAndDestination(t *testing.T) {
	s := testServer(t)
	s.ready = true
	s.credentials.Token = "guest-test-token"
	calls := 0
	s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/paste-image" || r.Header.Get("Authorization") != "Bearer guest-test-token" {
			t.Fatal("wrong destination or credentials")
		}
		var input map[string]string
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["id"] != "tab-1" || input["png"] != testPNG(t) {
			t.Fatal("image or target changed", err)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	}))
	body := `{"target":"browser","id":"tab-1","png":"` + testPNG(t) + `"}`
	path := "/api/input/image"
	if w := request(s, "POST", path, s.origin, body, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(s, "POST", path, "https://example.com", body, true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for _, bad := range []string{`{"target":"browser","png":"` + testPNG(t) + `"}`, `{"target":"host","id":"tab-1"}`, `{"target":"terminal","id":"missing","png":"` + testPNG(t) + `"}`, `{"target":"browser","id":"tab-1","png":"broken"}`} {
		if w := request(s, "POST", path, s.origin, bad, true); w.Code < 400 {
			t.Fatal("invalid image accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid input reached guest")
	}
	if w := request(s, "POST", path, s.origin, body, true); w.Code != 200 || calls != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	s.ready = false
	if w := request(s, "POST", path, s.origin, body, true); w.Code != 409 || calls != 1 {
		t.Fatal("offline input accepted")
	}
	s.ready = true
	s.account.lock()
	if w := request(s, "POST", path, s.origin, body, true); w.Code != 423 || calls != 1 {
		t.Fatal("locked account accepted an image")
	}
}
