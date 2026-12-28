// Package core 实现 .ncm 文件的解析与转换，不依赖任何界面库。
package core

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var coreKey = []byte("hzHRAmso5kInbaxW")
var metaKey = []byte("#14ljk_!\\]&0U<'(")

func aesECBDecrypt(key, data []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	for i := 0; i+16 <= len(data); i += 16 {
		block.Decrypt(out[i:i+16], data[i:i+16])
	}
	return out, nil
}

func unpad(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	n := int(b[len(b)-1])
	if n > 0 && n <= 16 && n <= len(b) {
		return b[:len(b)-n]
	}
	return b
}

// Meta 是 .ncm 内嵌的歌曲信息。
type Meta struct {
	MusicName string          `json:"musicName"`
	Artist    [][]interface{} `json:"artist"`
	Album     string          `json:"album"`
	Format    string          `json:"format"`
}

// ArtistNames 返回歌手名列表。
func (m Meta) ArtistNames() []string {
	var names []string
	for _, a := range m.Artist {
		if len(a) > 0 {
			if s, ok := a[0].(string); ok && s != "" {
				names = append(names, s)
			}
		}
	}
	return names
}

type header struct {
	meta        Meta
	img         []byte
	key         []byte
	audioOffset int
}

func parseHeader(data []byte) (*header, error) {
	h := &header{}
	if len(data) < 14 || string(data[:8]) != "CTENFDAM" {
		return nil, fmt.Errorf("不是有效的 .ncm 文件")
	}
	off := 10
	kl := int(binary.LittleEndian.Uint32(data[off:]))
	off += 4
	if off+kl > len(data) {
		return nil, fmt.Errorf("文件已损坏（密钥区越界）")
	}
	kd := make([]byte, kl)
	for i := 0; i < kl; i++ {
		kd[i] = data[off+i] ^ 0x64
	}
	off += kl
	kp, err := aesECBDecrypt(coreKey, kd)
	if err != nil {
		return nil, err
	}
	plain := unpad(kp)
	if len(plain) <= 17 {
		return nil, fmt.Errorf("文件已损坏（密钥无效）")
	}
	h.key = plain[17:]

	if off+4 > len(data) {
		return nil, fmt.Errorf("文件已损坏（信息区越界）")
	}
	ml := int(binary.LittleEndian.Uint32(data[off:]))
	off += 4
	if ml > 0 {
		if off+ml > len(data) {
			return nil, fmt.Errorf("文件已损坏（信息区越界）")
		}
		mr := make([]byte, ml)
		for i := 0; i < ml; i++ {
			mr[i] = data[off+i] ^ 0x63
		}
		off += ml
		if len(mr) > 22 {
			if raw, err := base64.StdEncoding.DecodeString(string(mr[22:])); err == nil {
				if mp, err := aesECBDecrypt(metaKey, raw); err == nil {
					if plain := unpad(mp); len(plain) > 6 {
						json.Unmarshal(plain[6:], &h.meta)
					}
				}
			}
		}
	}
	off += 5
	if off+8 > len(data) {
		return nil, fmt.Errorf("文件已损坏（封面区越界）")
	}
	cl := int(binary.LittleEndian.Uint32(data[off:]))
	off += 4
	il := int(binary.LittleEndian.Uint32(data[off:]))
	off += 4
	if il > 0 && off+il <= len(data) {
		h.img = data[off : off+il]
	}
	off += cl
	if off > len(data) {
		return nil, fmt.Errorf("文件已损坏（音频区越界）")
	}
	h.audioOffset = off
	return h, nil
}

// ReadMeta 只读取歌曲信息与封面，不解密音频（列表预览用）。
func ReadMeta(path string) (Meta, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Meta{}, nil, err
	}
	h, err := parseHeader(data)
	if err != nil {
		return Meta{}, nil, err
	}
	return h.meta, h.img, nil
}

func decryptAudio(data []byte, h *header) []byte {
	enc := data[h.audioOffset:]
	box := make([]int, 256)
	for i := range box {
		box[i] = i
	}
	j := 0
	for i := 0; i < 256; i++ {
		j = (box[i] + j + int(h.key[i%len(h.key)])) & 0xff
		box[i], box[j] = box[j], box[i]
	}
	audio := make([]byte, len(enc))
	for i := range enc {
		jj := (i + 1) & 0xff
		audio[i] = enc[i] ^ byte(box[(box[jj]+box[(box[jj]+jj)&0xff])&0xff])
	}
	return audio
}

func id3Frame(id string, payload []byte) []byte {
	var b bytes.Buffer
	b.WriteString(id)
	binary.Write(&b, binary.BigEndian, uint32(len(payload)))
	b.Write([]byte{0, 0})
	b.Write(payload)
	return b.Bytes()
}

func embedCover(audio []byte, m Meta, img []byte) []byte {
	if len(audio) > 10 && string(audio[:3]) == "ID3" {
		size := int(audio[6]&0x7f)<<21 | int(audio[7]&0x7f)<<14 | int(audio[8]&0x7f)<<7 | int(audio[9]&0x7f)
		if 10+size < len(audio) {
			audio = audio[10+size:]
		}
	}
	var frames bytes.Buffer
	text := func(id, s string) {
		if s != "" {
			// ID3v2.3 只认 Latin1 / UTF-16，写 UTF-8 会让 Windows 资源管理器
			// 解析失败、封面缩略图不显示。用 UTF-16LE + BOM。
			payload := []byte{1, 0xFF, 0xFE}
			for _, r := range s {
				if r > 0xFFFF {
					r -= 0x10000
					hi, lo := 0xD800+(r>>10), 0xDC00+(r&0x3FF)
					payload = append(payload, byte(hi), byte(hi>>8), byte(lo), byte(lo>>8))
				} else {
					payload = append(payload, byte(r), byte(r>>8))
				}
			}
			payload = append(payload, 0, 0)
			frames.Write(id3Frame(id, payload))
		}
	}
	text("TIT2", m.MusicName)
	text("TPE1", strings.Join(m.ArtistNames(), "/"))
	text("TALB", m.Album)
	if len(img) > 0 {
		mime := "image/jpeg"
		if len(img) > 4 && img[0] == 0x89 && img[1] == 'P' {
			mime = "image/png"
		}
		p := []byte{0}
		p = append(p, []byte(mime)...)
		p = append(p, 0, 3)
		p = append(p, []byte("Album cover")...)
		p = append(p, 0)
		p = append(p, img...)
		frames.Write(id3Frame("APIC", p))
	}
	size := frames.Len()
	header := []byte{'I', 'D', '3', 3, 0, 0, byte(size >> 21 & 0x7f), byte(size >> 14 & 0x7f), byte(size >> 7 & 0x7f), byte(size & 0x7f)}
	return append(append(header, frames.Bytes()...), audio...)
}

// Convert 把一个 .ncm 转成 MP3/FLAC 写到 outDir，返回输出路径。
// MP3 会嵌入歌名/歌手/专辑/封面；exportCover 为真时另导出封面原图。
func Convert(path, outDir string, exportCover bool) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h, err := parseHeader(data)
	if err != nil {
		return "", err
	}
	audio := decryptAudio(data, h)
	format := strings.ToLower(h.meta.Format)
	if format == "" {
		format = "mp3"
	}
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if format == "mp3" {
		audio = embedCover(audio, h.meta, h.img)
	} else if format == "flac" {
		audio = embedFlac(audio, h.meta, h.img)
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", err
	}
	out := filepath.Join(outDir, base+"."+format)
	for n := 1; ; n++ {
		if _, err := os.Stat(out); os.IsNotExist(err) {
			break
		}
		out = filepath.Join(outDir, fmt.Sprintf("%s (%d).%s", base, n, format))
	}
	if err := os.WriteFile(out, audio, 0644); err != nil {
		return "", err
	}
	if exportCover && len(h.img) > 0 {
		ext := "jpg"
		if len(h.img) > 4 && h.img[0] == 0x89 {
			ext = "png"
		}
		os.WriteFile(filepath.Join(outDir, base+"-cover."+ext), h.img, 0644)
	}
	return out, nil
}

// ---------- FLAC 内嵌封面与信息 ----------

// embedFlac 把封面（PICTURE 块）和歌名/歌手/专辑（Vorbis Comment）写进 FLAC 本体。
// 解析失败时原样返回，绝不弄坏音频数据。
func embedFlac(audio []byte, m Meta, img []byte) []byte {
	if len(audio) < 8 || string(audio[:4]) != "fLaC" {
		return audio
	}
	// 收集原有元数据块（去掉旧的 Vorbis Comment 和 PICTURE，避免重复）
	type block struct {
		typ  byte
		data []byte
	}
	var blocks []block
	off := 4
	for {
		if off+4 > len(audio) {
			return audio
		}
		last := audio[off]&0x80 != 0
		typ := audio[off] & 0x7f
		size := int(audio[off+1])<<16 | int(audio[off+2])<<8 | int(audio[off+3])
		if off+4+size > len(audio) {
			return audio
		}
		if typ != 4 && typ != 6 {
			blocks = append(blocks, block{typ, audio[off+4 : off+4+size]})
		}
		off += 4 + size
		if last {
			break
		}
	}
	if len(blocks) == 0 || blocks[0].typ != 0 {
		return audio // 没有 STREAMINFO 就不动
	}
	rest := audio[off:]

	// Vorbis Comment
	var vc bytes.Buffer
	vendor := "NCMConverter"
	binary.Write(&vc, binary.LittleEndian, uint32(len(vendor)))
	vc.WriteString(vendor)
	var comments []string
	if m.MusicName != "" {
		comments = append(comments, "TITLE="+m.MusicName)
	}
	for _, n := range m.ArtistNames() {
		comments = append(comments, "ARTIST="+n)
	}
	if m.Album != "" {
		comments = append(comments, "ALBUM="+m.Album)
	}
	binary.Write(&vc, binary.LittleEndian, uint32(len(comments)))
	for _, c := range comments {
		binary.Write(&vc, binary.LittleEndian, uint32(len(c)))
		vc.WriteString(c)
	}
	blocks = append(blocks, block{4, vc.Bytes()})

	// PICTURE
	if len(img) > 0 {
		mime := "image/jpeg"
		if len(img) > 4 && img[0] == 0x89 && img[1] == 'P' {
			mime = "image/png"
		}
		var pic bytes.Buffer
		binary.Write(&pic, binary.BigEndian, uint32(3)) // 封面图
		binary.Write(&pic, binary.BigEndian, uint32(len(mime)))
		pic.WriteString(mime)
		binary.Write(&pic, binary.BigEndian, uint32(0)) // 描述为空
		for i := 0; i < 4; i++ {                        // 宽/高/色深/颜色数，未知填 0
			binary.Write(&pic, binary.BigEndian, uint32(0))
		}
		binary.Write(&pic, binary.BigEndian, uint32(len(img)))
		pic.Write(img)
		blocks = append(blocks, block{6, pic.Bytes()})
	}

	var out bytes.Buffer
	out.WriteString("fLaC")
	for i, b := range blocks {
		head := b.typ
		if i == len(blocks)-1 {
			head |= 0x80
		}
		out.WriteByte(head)
		out.Write([]byte{byte(len(b.data) >> 16), byte(len(b.data) >> 8), byte(len(b.data))})
		out.Write(b.data)
	}
	out.Write(rest)
	return out.Bytes()
}
