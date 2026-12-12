package shardio

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/checksum"
)

func writeSource(t *testing.T, root, name string, data []byte) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestPackBinModesEquivalent(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "a.bin", bytes.Repeat([]byte("a"), 3<<20+17))
	writeSource(t, root, "b.bin", bytes.Repeat([]byte("b"), 2<<20+3))
	segs := []Segment{
		{Path: "a.bin", Offset: 7, Size: 2<<20 + 11, FileID: 1, FileSize: 3<<20 + 17},
		{Path: "b.bin", Offset: 0, Size: 2<<20 + 3, FileID: 2, FileSize: 2<<20 + 3},
	}

	for _, compress := range []string{"", "zstd", "xz", "segment:zstd", "segment:xz"} {
		t.Run("compress="+compress, func(t *testing.T) {
			legacyPath := filepath.Join(t.TempDir(), "legacy.bin")
			streamPath := filepath.Join(t.TempDir(), "stream.bin")
			legacy, err := PackBin(PackConfig{
				Compress: compress, SourceRoot: root, Mode: ModeLegacy, ChunkSize: 1 << 20,
			}, segs, legacyPath)
			if err != nil {
				t.Fatalf("legacy: %v", err)
			}
			stream, err := PackBin(PackConfig{
				Compress: compress, SourceRoot: root, Mode: ModeStream, ChunkSize: 1 << 20,
			}, segs, streamPath)
			if err != nil {
				t.Fatalf("stream: %v", err)
			}

			legacyData, err := os.ReadFile(legacyPath)
			if err != nil {
				t.Fatal(err)
			}
			streamData, err := os.ReadFile(streamPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(legacyData, streamData) {
				t.Fatalf("output differs: legacy=%d stream=%d bytes", len(legacyData), len(streamData))
			}
			if legacy.Checksum != stream.Checksum || legacy.Size != stream.Size {
				t.Fatalf("result differs: legacy=%+v stream=%+v", legacy, stream)
			}
			if len(legacy.SegmentInfos) != len(stream.SegmentInfos) {
				t.Fatalf("segment count differs")
			}
			for i := range legacy.SegmentInfos {
				if legacy.SegmentInfos[i] != stream.SegmentInfos[i] {
					t.Fatalf("segment %d differs: legacy=%+v stream=%+v",
						i, legacy.SegmentInfos[i], stream.SegmentInfos[i])
				}
			}
			want, _, err := HashFile(streamPath, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if want != stream.Checksum {
				t.Fatalf("checksum=%s want=%s", stream.Checksum, want)
			}
		})
	}
}

func TestAtomicWriterAbortLeavesNoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.bin")
	w, err := NewAtomicWriter(path, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	w.Abort()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("final file should not exist, err=%v", err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file should not exist, err=%v", err)
	}
}

func TestHashWriterSerialHashMatchesDefault(t *testing.T) {
	data := bytes.Repeat([]byte("blake3-serial-hash"), 1<<20)
	var parallel, serial bytes.Buffer
	wp := NewHashWriter(&parallel)
	ws := NewHashWriterSerialHash(&serial)
	for off := 0; off < len(data); off += 12345 {
		end := off + 12345
		if end > len(data) {
			end = len(data)
		}
		if _, err := wp.Write(data[off:end]); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Write(data[off:end]); err != nil {
			t.Fatal(err)
		}
	}
	if wp.Sum() != ws.Sum() {
		t.Fatalf("serial checksum=%s, default=%s", ws.Sum(), wp.Sum())
	}
}

func TestHashFileUsesBLAKE3(t *testing.T) {
	root := t.TempDir()
	data := bytes.Repeat([]byte("blake3-file"), 1<<20)
	writeSource(t, root, "data.bin", data)
	path := filepath.Join(root, "data.bin")
	got, size, err := HashFile(path, DefaultChunkSize)
	if err != nil {
		t.Fatal(err)
	}
	if size != int64(len(data)) {
		t.Fatalf("size=%d, want %d", size, len(data))
	}
	if want := checksum.Hex(data); got != want {
		t.Fatalf("checksum=%s, want %s", got, want)
	}
}
