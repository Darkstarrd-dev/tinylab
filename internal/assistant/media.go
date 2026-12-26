package assistant

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/fsutil"
	"github.com/tinylab/tinylab/internal/logredact"
)

const (
	// MediaDirName 是配置目录下存放助手多模态图片附件的独立子目录名。
	MediaDirName = "assistant-media"
	// MaxImagesPerRun 限制单条用户消息最多携带的图片张数。
	MaxImagesPerRun = 4
	// MaxSingleImageBytes 限制单张图片解码后的最大字节数（5 MiB）。
	MaxSingleImageBytes = 5 << 20
	// MaxTotalImageBytes 限制单次请求所有图片解码后的总字节数（16 MiB）。
	MaxTotalImageBytes = 16 << 20
	// MaxImageNameRunes 限制附件展示名的最大字符数。
	MaxImageNameRunes = 120
)

var (
	// ErrInvalidMedia 表示图片附件未通过张数、格式、大小或魔数校验。
	ErrInvalidMedia = errors.New("invalid image attachment")
	// ErrMediaNotFound 表示请求的媒体文件不存在或已被清理。
	ErrMediaNotFound = errors.New("media not found")
	// ErrSessionForbidden 表示当前 owner 无权访问或修改已绑定其他 owner 的会话。
	ErrSessionForbidden = errors.New("session belongs to another owner")
)

// uuidV4Regex 严格匹配标准小写 UUID v4，从根源阻断路径穿越与异常后缀。
var uuidV4Regex = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var mimeToExt = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/webp": ".webp",
	"image/gif":  ".gif",
}

var extToMime = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// ImageAttachmentInput 是 POST /api/assistant/runs 接收的单张图片输入。
type ImageAttachmentInput struct {
	DataURL string `json:"dataUrl"`
	// Name 仅用于前端展示，严禁参与任何文件路径拼接。
	Name string `json:"name,omitempty"`
}

// MediaAttachment 是会话历史中存储的轻量化图片元数据引用（不含 base64）。
type MediaAttachment struct {
	MediaID   string `json:"mediaId"`
	MimeType  string `json:"mimeType"`
	SizeBytes int    `json:"sizeBytes"`
	Name      string `json:"name,omitempty"`
}

// DecodedImage 是通过四重安全校验后的内存图片数据。
type DecodedImage struct {
	MimeType string
	Ext      string
	Data     []byte
	Name     string
}

// IsValidMediaUUID 严格校验 mediaId 是否为合法小写 UUID v4。
func IsValidMediaUUID(id string) bool {
	return uuidV4Regex.MatchString(id)
}

// ExtForMime 返回白名单 MIME 对应的安全文件扩展名。
func ExtForMime(mimeType string) (string, bool) {
	ext, ok := mimeToExt[strings.ToLower(strings.TrimSpace(mimeType))]
	return ext, ok
}

// MimeForExt 返回白名单扩展名对应的精确 MIME 类型。
func MimeForExt(ext string) (string, bool) {
	m, ok := extToMime[strings.ToLower(strings.TrimSpace(ext))]
	return m, ok
}

// newUUIDv4 使用 crypto/rand 生成标准小写 RFC 4122 UUID v4。
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate media uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// sniffImageMime 基于真实文件头魔数识别白名单图片 MIME，杜绝 MIME 伪造。
func sniffImageMime(data []byte) string {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg"
	}
	if len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))) {
		return "image/gif"
	}
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	return ""
}

// sanitizeAttachmentName 清洗展示用文件名（去路径分隔符与控制字符、脱敏并截断）。
func sanitizeAttachmentName(name string) string {
	if name == "" {
		return ""
	}
	// 只保留基名并去除路径分隔符
	name = strings.ReplaceAll(name, "\\", "/")
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		name = name[idx+1:]
	}
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(logredact.RedactText(b.String()))
	runes := []rune(clean)
	if len(runes) > MaxImageNameRunes {
		clean = string(runes[:MaxImageNameRunes])
	}
	return clean
}

// DecodeAndValidateDataURL 执行 MIME 白名单、解码前体积粗估、解码后上限及魔数头校验。
func DecodeAndValidateDataURL(raw string) (string, string, []byte, error) {
	if !strings.HasPrefix(raw, "data:") {
		return "", "", nil, fmt.Errorf("%w: must be a base64 data URL", ErrInvalidMedia)
	}
	rest := strings.TrimPrefix(raw, "data:")
	commaIdx := strings.IndexByte(rest, ',')
	if commaIdx <= 0 {
		return "", "", nil, fmt.Errorf("%w: malformed data URL", ErrInvalidMedia)
	}
	meta := rest[:commaIdx]
	payload := rest[commaIdx+1:]
	if !strings.HasSuffix(strings.ToLower(meta), ";base64") {
		return "", "", nil, fmt.Errorf("%w: data URL must be base64-encoded", ErrInvalidMedia)
	}
	mimeType := strings.ToLower(strings.TrimSpace(meta[:len(meta)-len(";base64")]))
	ext, ok := ExtForMime(mimeType)
	if !ok {
		return "", "", nil, fmt.Errorf("%w: unsupported image MIME type %q", ErrInvalidMedia, mimeType)
	}

	// 解码前去除空白字符并粗估体积上限，防止恶意超长 base64 导致内存放大。
	if strings.ContainsAny(payload, "\r\n\t ") {
		payload = strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == '\t' || r == ' ' {
				return -1
			}
			return r
		}, payload)
	}
	if len(payload) == 0 {
		return "", "", nil, fmt.Errorf("%w: empty image payload", ErrInvalidMedia)
	}
	// base64 编码后每 4 字节对应最多 3 字节原始数据，先粗估拦截。
	estimatedMax := ((len(payload) + 3) / 4) * 3
	if estimatedMax > MaxSingleImageBytes+3 {
		return "", "", nil, fmt.Errorf("%w: image exceeds %d bytes limit", ErrInvalidMedia, MaxSingleImageBytes)
	}

	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", "", nil, fmt.Errorf("%w: invalid base64 payload", ErrInvalidMedia)
	}
	if len(decoded) == 0 {
		return "", "", nil, fmt.Errorf("%w: decoded image is empty", ErrInvalidMedia)
	}
	if len(decoded) > MaxSingleImageBytes {
		return "", "", nil, fmt.Errorf("%w: image exceeds %d bytes limit", ErrInvalidMedia, MaxSingleImageBytes)
	}
	sniffed := sniffImageMime(decoded)
	if sniffed == "" || sniffed != mimeType {
		return "", "", nil, fmt.Errorf("%w: image content does not match declared MIME type %q", ErrInvalidMedia, mimeType)
	}
	return mimeType, ext, decoded, nil
}

// ValidateAndDecodeImages 对一次请求的全部图片附件执行四重硬校验。
func ValidateAndDecodeImages(inputs []ImageAttachmentInput) ([]DecodedImage, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > MaxImagesPerRun {
		return nil, fmt.Errorf("%w: too many images (%d > %d)", ErrInvalidMedia, len(inputs), MaxImagesPerRun)
	}
	out := make([]DecodedImage, 0, len(inputs))
	totalBytes := 0
	for i, in := range inputs {
		mimeType, ext, data, err := DecodeAndValidateDataURL(in.DataURL)
		if err != nil {
			return nil, fmt.Errorf("image[%d]: %w", i, err)
		}
		totalBytes += len(data)
		if totalBytes > MaxTotalImageBytes {
			return nil, fmt.Errorf("%w: total decoded image size exceeds %d bytes limit", ErrInvalidMedia, MaxTotalImageBytes)
		}
		out = append(out, DecodedImage{
			MimeType: mimeType,
			Ext:      ext,
			Data:     data,
			Name:     sanitizeAttachmentName(in.Name),
		})
	}
	return out, nil
}

// MediaStore 负责助手多模态图片的原子外置落盘、读取与并发安全孤儿 GC。
// 通过 inFlight 引用计数在落盘前预占保护，杜绝 GC 与并发写入之间的 TOCTOU 误删。
type MediaStore struct {
	dir      string
	logger   *console.Logger
	mu       sync.Mutex
	inFlight map[string]int
}

// NewMediaStore 创建绑定到指定目录的 MediaStore。
func NewMediaStore(dir string, logger *console.Logger) *MediaStore {
	return &MediaStore{
		dir:      dir,
		logger:   logger,
		inFlight: make(map[string]int),
	}
}

// Dir 返回媒体文件落盘目录。
func (s *MediaStore) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// SaveBatch 原子校验并落盘一批图片附件。
// 返回的每个 MediaID 均已处于 inFlight 保护态，调用方在会话 Save 完成后必须调用 ReleaseInFlight。
func (s *MediaStore) SaveBatch(inputs []ImageAttachmentInput) ([]MediaAttachment, error) {
	if s == nil {
		return nil, fmt.Errorf("media store is not configured")
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	decoded, err := ValidateAndDecodeImages(inputs)
	if err != nil {
		return nil, err
	}
	return s.SaveDecodedBatch(decoded)
}

// SaveDecodedBatch 直接将已通过 ValidateAndDecodeImages 校验的图片原子落盘并预占 inFlight 引用计数。
func (s *MediaStore) SaveDecodedBatch(decoded []DecodedImage) ([]MediaAttachment, error) {
	if s == nil {
		return nil, fmt.Errorf("media store is not configured")
	}
	if len(decoded) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create media dir: %w", err)
	}

	attachments := make([]MediaAttachment, 0, len(decoded))
	writtenPaths := make([]string, 0, len(decoded))
	rollback := func() {
		for _, p := range writtenPaths {
			_ = os.Remove(p)
		}
		s.ReleaseInFlight(attachments)
	}

	for _, img := range decoded {
		id, err := newUUIDv4()
		if err != nil {
			rollback()
			return nil, err
		}
		// 必须在写盘前预占 inFlight，彻底消除写盘与并发 GC 间的 TOCTOU 窗口。
		s.mu.Lock()
		s.inFlight[id]++
		s.mu.Unlock()

		att := MediaAttachment{
			MediaID:   id,
			MimeType:  img.MimeType,
			SizeBytes: len(img.Data),
			Name:      img.Name,
		}
		attachments = append(attachments, att)

		path := filepath.Join(s.dir, id+img.Ext)
		if err := fsutil.AtomicWrite(path, img.Data, 0o600); err != nil {
			rollback()
			return nil, fmt.Errorf("write media file: %w", err)
		}
		writtenPaths = append(writtenPaths, path)
	}
	return attachments, nil
}

// ReleaseInFlight 释放在途保护引用计数（应在会话 Save 完成或请求失败回滚后调用）。
func (s *MediaStore) ReleaseInFlight(attachments []MediaAttachment) {
	if s == nil || len(attachments) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, att := range attachments {
		if att.MediaID == "" {
			continue
		}
		if n := s.inFlight[att.MediaID]; n <= 1 {
			delete(s.inFlight, att.MediaID)
		} else {
			s.inFlight[att.MediaID] = n - 1
		}
	}
}

// RemoveAttachments 立即移除一批不再引用的媒体文件（用于写入失败回滚）。
func (s *MediaStore) RemoveAttachments(attachments []MediaAttachment) {
	if s == nil || len(attachments) == 0 {
		return
	}
	for _, att := range attachments {
		if !IsValidMediaUUID(att.MediaID) {
			continue
		}
		ext, ok := ExtForMime(att.MimeType)
		if !ok {
			continue
		}
		_ = os.Remove(filepath.Join(s.dir, att.MediaID+ext))
	}
}

// Exists 轻量检测指定 mediaID 与白名单 mimeType 对应的媒体文件是否存在（不读取文件内容）。
func (s *MediaStore) Exists(mediaID, mimeType string) bool {
	if s == nil || s.dir == "" || !IsValidMediaUUID(mediaID) {
		return false
	}
	ext, ok := ExtForMime(mimeType)
	if !ok {
		return false
	}
	fi, err := os.Stat(filepath.Join(s.dir, mediaID+ext))
	return err == nil && !fi.IsDir()
}

// LoadBytes 根据 mediaId 与白名单 mimeType 读取图片原始字节。
func (s *MediaStore) LoadBytes(mediaID, mimeType string) ([]byte, error) {
	if s == nil || s.dir == "" {
		return nil, ErrMediaNotFound
	}
	if !IsValidMediaUUID(mediaID) {
		return nil, fmt.Errorf("%w: invalid media id", ErrInvalidMedia)
	}
	ext, ok := ExtForMime(mimeType)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported mime type", ErrInvalidMedia)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, mediaID+ext))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrMediaNotFound
		}
		return nil, err
	}
	return data, nil
}

// FindFile 校验 UUID v4 并在白名单后缀中查找媒体文件，返回字节与精确 MIME 类型。
func (s *MediaStore) FindFile(mediaID string) ([]byte, string, error) {
	if s == nil || s.dir == "" {
		return nil, "", ErrMediaNotFound
	}
	if !IsValidMediaUUID(mediaID) {
		return nil, "", fmt.Errorf("%w: invalid media id", ErrInvalidMedia)
	}
	for _, ext := range []string{".png", ".jpg", ".webp", ".gif"} {
		mimeType := extToMime[ext]
		data, err := os.ReadFile(filepath.Join(s.dir, mediaID+ext))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, "", err
		}
		return data, mimeType, nil
	}
	return nil, "", ErrMediaNotFound
}

// GCOrphans 删除既不在活跃会话引用集合中、也不在 inFlight 保护集合中的孤儿媒体文件。
// 必须在持有 s.mu 期间调用 refProvider 实时采集最新引用集合，配合严格单向锁序
// MediaStore.mu -> SessionStore.mu (RLock) -> MemorySessionStore.mu (RLock)，彻底闭合 TOCTOU 窗口。
// 跳过目录及含 .tmp 的原子写入临时文件。返回实际删除的文件数。
func (s *MediaStore) GCOrphans(refProvider func() map[string]bool) int {
	if s == nil || s.dir == "" {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var referenced map[string]bool
	if refProvider != nil {
		referenced = refProvider()
	}

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if !os.IsNotExist(err) && s.logger != nil {
			s.logger.Warn("assistant media: gc readdir %s failed: %v", s.dir, err)
		}
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.Contains(name, ".tmp") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if _, ok := MimeForExt(ext); !ok {
			continue
		}
		id := strings.TrimSuffix(name, filepath.Ext(name))
		if !IsValidMediaUUID(id) {
			continue
		}
		if referenced != nil && referenced[id] {
			continue
		}
		if s.inFlight[id] > 0 {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err == nil {
			removed++
		}
	}
	return removed
}
