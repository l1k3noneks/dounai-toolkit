package vocal

import "testing"

func TestIsAudio(t *testing.T) {
	for _, p := range []string{"a.mp3", "b.FLAC", "c.wav", "d.m4a", "e.ogg"} {
		if !IsAudio(p) {
			t.Errorf("%s 应为音频", p)
		}
	}
	for _, p := range []string{"a.ncm", "b.mp4", "c.txt"} {
		if IsAudio(p) {
			t.Errorf("%s 不应为音频", p)
		}
	}
}

func TestStemNames(t *testing.T) {
	v, i := StemNames("D:/音乐/周杰伦 - 晴天.flac", "wav")
	if v != "周杰伦 - 晴天_人声.wav" || i != "周杰伦 - 晴天_伴奏.wav" {
		t.Errorf("命名不对: %s %s", v, i)
	}
	v, _ = StemNames("song.mp3", "mp3")
	if v != "song_人声.mp3" {
		t.Errorf("mp3 命名不对: %s", v)
	}
}

func TestUniquePath(t *testing.T) {
	exists := map[string]bool{"/o/a_人声.wav": true, "/o/a_人声 (1).wav": true}
	got := UniquePath("/o/a_人声.wav", func(p string) bool { return exists[p] })
	if got != "/o/a_人声 (2).wav" {
		t.Errorf("got %s", got)
	}
}

func TestDeviceArg(t *testing.T) {
	if DeviceArg(0) != "auto" || DeviceArg(1) != "gpu" || DeviceArg(2) != "cpu" {
		t.Error("设备参数映射不对")
	}
}

func TestChunkCount(t *testing.T) {
	if ChunkCount(0) != 0 || ChunkCount(44100*20) != 4 || ChunkCount(GenSamples) != 1 {
		t.Error("分块数不对")
	}
}
