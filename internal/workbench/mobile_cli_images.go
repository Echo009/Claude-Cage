package workbench

import (
	"bytes"
	"context"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/http"
	"slices"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

func (v mobileSession) hasMessageImage(key string) bool {
	if !v.TerminalAvailable || v.Archived || v.mediaConfig == "" {
		return false
	}
	for _, turn := range v.Turns {
		if slices.Contains(turn.PromptImages, key) || slices.Contains(turn.Images, key) {
			return true
		}
	}
	return false
}

type messageImagePart struct {
	Size       int64
	Data, Head []byte
}

func (s *Server) readMessageImage(ctx context.Context, v mobileSession, key string, offset, length int64) (messageImagePart, bool) {
	var part messageImagePart
	err := s.runCLIChannel(ctx, "message-image", map[string]any{
		"cli_id": v.mediaCLI, "config": v.mediaConfig, "image": key, "offset": offset, "length": length,
	}, &part)
	return part, err == nil && part.Size > offset && int64(len(part.Data)) == min(length, part.Size-offset)
}

func (s *Server) mobileMessageImage(w http.ResponseWriter, r *http.Request, v mobileSession, in mediaChunkRequest) {
	if !v.hasMessageImage(in.Image) {
		http.Error(w, "此文件没有出现在会话中。", http.StatusForbidden)
		return
	}
	if in.Version != "" && in.Version != in.Image {
		http.Error(w, "文件已变化，请重新加载预览。", http.StatusConflict)
		return
	}
	part, mime, ok := s.loadMessageImage(w, r.Context(), v, in)
	if !ok || r.Context().Err() != nil {
		return
	}
	// A session can be archived, moved to another account or removed while
	// its image is being read. Never deliver a result to a replacement session.
	current, _, authorized := s.authorizedMobileSessionRecord(w, r)
	if !authorized {
		return
	}
	if current.mediaCLI != v.mediaCLI || current.mediaConfig != v.mediaConfig || !current.hasMessageImage(in.Image) {
		http.Error(w, "文件已变化，请重新加载预览。", http.StatusConflict)
		return
	}
	jsonReply(w, map[string]any{"mime": mime, "size": part.Size, "version": in.Image, "data": part.Data})
}

// Serialize full source decodes only. Slow mobile connections must not hold
// the decoder lock while the preview is being transferred.
func (s *Server) loadMessageImage(w http.ResponseWriter, ctx context.Context, v mobileSession, in mediaChunkRequest) (messageImagePart, string, bool) {
	length := int64(mobileMediaChunk)
	if in.Thumbnail {
		s.mobileCLI.thumbnailMu.Lock()
		defer s.mobileCLI.thumbnailMu.Unlock()
		// Stay within the existing 4 MiB control-channel JSON budget.
		length = 2 << 20
	}
	part, ok := s.readMessageImage(ctx, v, in.Image, in.Offset, length)
	if !ok {
		http.Error(w, "文件已变化，请重新加载预览。", http.StatusConflict)
		return messageImagePart{}, "", false
	}
	if part.Size > maxImageBytes {
		http.Error(w, "图片过大，超出 20 MB 上限。", http.StatusRequestEntityTooLarge)
		return messageImagePart{}, "", false
	}
	mime := http.DetectContentType(part.Head)
	switch mime {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
	default:
		http.Error(w, "此文件的格式无法在手机预览。", http.StatusUnsupportedMediaType)
		return messageImagePart{}, "", false
	}
	if in.Offset > 0 {
		return part, mime, true
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(part.Data))
	if err != nil || "image/"+format != mime || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		http.Error(w, "图片尺寸无效。", http.StatusUnsupportedMediaType)
		return messageImagePart{}, "", false
	}
	if !in.Thumbnail {
		return part, mime, true
	}
	for int64(len(part.Data)) < part.Size {
		next, ok := s.readMessageImage(ctx, v, in.Image, int64(len(part.Data)), length)
		if !ok || part.Size != next.Size {
			http.Error(w, "文件已变化，请重新加载预览。", http.StatusConflict)
			return messageImagePart{}, "", false
		}
		part.Data = append(part.Data, next.Data...)
	}
	part.Data, err = messageThumbnail(part.Data)
	if err != nil {
		http.Error(w, "此文件的格式无法在手机预览。", http.StatusUnsupportedMediaType)
		return messageImagePart{}, "", false
	}
	part.Size = int64(len(part.Data))
	return part, "image/png", true
}

func messageThumbnail(data []byte) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	width, height := src.Bounds().Dx(), src.Bounds().Dy()
	const edge = 320
	scale := max(width, height, edge)
	dst := image.NewNRGBA(image.Rect(0, 0, max(1, width*edge/scale), max(1, height*edge/scale)))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	if err := png.Encode(&out, dst); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
