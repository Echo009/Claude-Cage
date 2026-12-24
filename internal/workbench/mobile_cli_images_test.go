//go:build !windows

package workbench

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// Exercise the real transcript reader over the isolated SSH server, including
// the exact IDs and chunk responses exchanged with a paired phone.
func TestMobileMessageImages(t *testing.T) {
	s, id, project := metadataFixture(t)
	home, _ := filepath.EvalSymlinks(t.TempDir())
	config := filepath.Join(home, ".claude")
	var archiveDuringRead atomic.Bool
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin:/usr/local/bin", "CLAUDE_CONFIG_DIR=" + config}, func(command string) string {
		if archiveDuringRead.Swap(false) {
			if err := s.setSessionArchived(id, true, nil); err != nil {
				t.Error(err)
			}
		}
		return command
	})
	record, err := s.mobileCLI.record(s.profile, id)
	if err != nil {
		t.Fatal(err)
	}
	record.Resume, record.GuestConfig, record.GuestWorkspace, record.TerminalID = true, config, guestPath(project), ""
	if err := writePrivate(mobileRecordPath(s.profile, id), record); err != nil {
		t.Fatal(err)
	}
	history := filepath.Join(config, "projects", "fixture", record.CLIID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(history), 0700); err != nil {
		t.Fatal(err)
	}
	var picture bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 1200, 536))); err != nil {
		t.Fatal(err)
	}
	if picture.Len() <= mobileMediaChunk {
		t.Fatal("fixture must span multiple chunks")
	}
	block := func(data []byte) any {
		return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": data}}
	}
	var transcript bytes.Buffer
	for _, role := range []string{"user", "assistant"} {
		row := map[string]any{"cwd": guestPath(project), "uuid": uuid.NewString(), "type": role, "message": map[string]any{"content": []any{block(picture.Bytes()), block([]byte("<svg></svg>"))}}}
		if err := json.NewEncoder(&transcript).Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(history, transcript.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	s.ready = true
	endpoint := "/api/mobile/cli/sessions/" + id
	view := request(s, "GET", endpoint, s.origin, "", true)
	var result struct {
		Turns []struct {
			PromptImages []string `json:"prompt_images"`
			Images       []string `json:"images"`
		} `json:"turns"`
	}
	if json.Unmarshal(view.Body.Bytes(), &result) != nil || view.Code != 200 || len(result.Turns) != 1 || len(result.Turns[0].PromptImages) != 2 || len(result.Turns[0].Images) != 2 {
		t.Fatalf("image-only turn lost or mispaired: status=%d body=%.240s", view.Code, view.Body.Bytes())
	}
	if view.Body.Len() > 4096 || bytes.Contains(view.Body.Bytes(), []byte(config)) || bytes.Contains(view.Body.Bytes(), []byte(base64.StdEncoding.EncodeToString(picture.Bytes()[:48]))) {
		t.Fatal("session snapshot included image bytes or a host config path")
	}
	type part struct {
		Mime, Version string
		Size          int
		Data          []byte
	}
	get := func(body map[string]any, status int) part {
		t.Helper()
		data, _ := json.Marshal(body)
		w := request(s, "POST", endpoint+"/media", s.origin, string(data), true)
		if w.Code != status {
			t.Fatalf("media got %d, want %d: %.120s", w.Code, status, w.Body.Bytes())
		}
		var p part
		if status == 200 && json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal("invalid media reply")
		}
		return p
	}
	user, reply := result.Turns[0].PromptImages[0], result.Turns[0].Images[0]
	thumb := get(map[string]any{"image": user, "thumbnail": true}, 200)
	cfg, err := png.DecodeConfig(bytes.NewReader(thumb.Data))
	if err != nil || cfg.Width >= 1200 || cfg.Height >= 536 || len(thumb.Data) >= picture.Len() {
		t.Fatalf("preview did not downscale: %v %v", cfg, err)
	}
	first := get(map[string]any{"image": reply}, 200)
	if first.Mime != "image/png" || first.Version == "" || first.Size != picture.Len() || len(first.Data) != mobileMediaChunk {
		t.Fatal("invalid first chunk")
	}
	data := first.Data
	for len(data) < first.Size {
		part := get(map[string]any{"image": reply, "offset": len(data), "version": first.Version}, 200)
		if len(part.Data) == 0 || part.Version != first.Version || part.Size != first.Size || part.Mime != first.Mime {
			t.Fatal("invalid continuation")
		}
		data = append(data, part.Data...)
	}
	if !bytes.Equal(data, picture.Bytes()) {
		t.Fatal("original not preserved")
	}
	get(map[string]any{"image": user, "reference": "unrelated.png"}, 400)
	get(map[string]any{"image": reply, "offset": 1, "version": "stale"}, 409)
	get(map[string]any{"image": result.Turns[0].Images[1]}, 415)
	get(map[string]any{"image": "../../other.jsonl"}, 403)
	other, err := s.mobileCLI.create(s.profile, project, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	original := endpoint
	endpoint = "/api/mobile/cli/sessions/" + other.ID
	get(map[string]any{"image": user}, 403)
	endpoint = original
	if err := os.WriteFile(history, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	get(map[string]any{"image": user}, 409)
	if err := os.WriteFile(history, transcript.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	// Trigger the SSH fixture hook after the handler admits the request.
	s.link().session.close()
	archiveDuringRead.Store(true)
	get(map[string]any{"image": user}, 409)
	get(map[string]any{"image": user}, 409) // Already archived before the next read.
}
