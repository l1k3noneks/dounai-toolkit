package core

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// 用真实 .ncm 样本验证：转出的 MP3 本体带 APIC 封面帧（Windows 资源管理器可读的写法），
// 且不另外生成封面图文件。
func TestConvertEmbedsCover(t *testing.T) {
	sample := os.Getenv("NCM_SAMPLE")
	if sample == "" {
		t.Skip("未设置 NCM_SAMPLE")
	}
	outDir := t.TempDir()
	out, err := Convert(sample, outDir, false)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(outDir)
	if len(entries) != 1 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("应只生成 1 个一体文件，实际 %v", names)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:3]) != "ID3" || data[3] != 3 {
		t.Fatalf("不是 ID3v2.3 头：%q v%d", data[:3], data[3])
	}
	size := int(data[6]&0x7f)<<21 | int(data[7]&0x7f)<<14 | int(data[8]&0x7f)<<7 | int(data[9]&0x7f)
	frames := map[string][]byte{}
	for off := 10; off+10 <= 10+size; {
		id := string(data[off : off+4])
		fsz := int(binary.BigEndian.Uint32(data[off+4:]))
		if fsz <= 0 || off+10+fsz > len(data) {
			break
		}
		frames[id] = data[off+10 : off+10+fsz]
		off += 10 + fsz
	}
	apic, ok := frames["APIC"]
	if !ok {
		t.Fatalf("MP3 本体没有 APIC 封面帧，已有帧：%v", frames)
	}
	if apic[0] != 0 {
		t.Fatalf("APIC 编码字节应为 0，实际 %d（Windows 不认 UTF-8 的 v2.3）", apic[0])
	}
	if !bytes.Contains(apic, []byte("image/jpeg")) && !bytes.Contains(apic, []byte("image/png")) {
		t.Fatal("APIC 缺少图片 MIME")
	}
	if len(apic) < 10000 {
		t.Fatalf("APIC 封面数据太小：%d 字节", len(apic))
	}
	for _, id := range []string{"TIT2", "TPE1"} {
		f, ok := frames[id]
		if !ok || len(f) < 3 || f[0] != 1 || f[1] != 0xFF || f[2] != 0xFE {
			t.Fatalf("%s 应为 UTF-16LE+BOM，实际 %v", id, f)
		}
	}
	t.Logf("输出 %s，APIC %d 字节", filepath.Base(out), len(apic))
}

// 合成最小 FLAC，验证 PICTURE + Vorbis Comment 写入且音频数据原样保留。
func TestEmbedFlac(t *testing.T) {
	streamInfo := make([]byte, 34)
	audio := []byte("fLaC")
	audio = append(audio, 0x80, 0, 0, 34) // 最后一块，STREAMINFO
	audio = append(audio, streamInfo...)
	audio = append(audio, []byte("FAKEFRAMES")...)

	img := append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, 100)...)
	m := Meta{MusicName: "测试歌", Album: "测试专辑", Artist: [][]interface{}{{"歌手甲"}}}
	out := embedFlac(audio, m, img)

	if !bytes.HasSuffix(out, []byte("FAKEFRAMES")) {
		t.Fatal("音频帧数据被破坏")
	}
	if !bytes.Contains(out, []byte("TITLE=测试歌")) || !bytes.Contains(out, []byte("ARTIST=歌手甲")) {
		t.Fatal("Vorbis Comment 未写入")
	}
	if !bytes.Contains(out, img) {
		t.Fatal("PICTURE 封面未写入")
	}
	// 校验块链：最后一块标志只出现在最后一个元数据块
	off := 4
	types := []byte{}
	for {
		last := out[off]&0x80 != 0
		types = append(types, out[off]&0x7f)
		size := int(out[off+1])<<16 | int(out[off+2])<<8 | int(out[off+3])
		off += 4 + size
		if last {
			break
		}
	}
	if string(types) != string([]byte{0, 4, 6}) {
		t.Fatalf("元数据块顺序应为 STREAMINFO/VorbisComment/PICTURE，实际 %v", types)
	}
}
