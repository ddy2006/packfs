package dataset

import "testing"

func TestGenerateShardDefsForFormatBinAvoidsSplittingSmallFiles(t *testing.T) {
	defs, err := GenerateShardDefsForFormat([]*File{
		{FilePath: "a.dat", FileSize: 6},
		{FilePath: "b.dat", FileSize: 6},
		{FilePath: "c.dat", FileSize: 4},
	}, 10, 1, "bin")
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 {
		t.Fatalf("defs = %d, want 2", len(defs))
	}
	if len(defs[0].Segments) != 1 || defs[0].Segments[0].FilePath != "a.dat" {
		t.Fatalf("shard 0 = %+v", defs[0].Segments)
	}
	if defs[0].Segments[0].FileOffset != 0 || defs[0].Segments[0].SegmentSize != 6 {
		t.Fatalf("shard 0 segment = %+v", defs[0].Segments[0])
	}
	if len(defs[1].Segments) != 2 {
		t.Fatalf("shard 1 segments = %d, want 2", len(defs[1].Segments))
	}
	if defs[1].Segments[0].FilePath != "b.dat" || defs[1].Segments[1].FilePath != "c.dat" {
		t.Fatalf("shard 1 order = %+v", defs[1].Segments)
	}
	if defs[0].Seq != 0 || defs[1].Seq != 1 {
		t.Fatalf("seqs = %d,%d", defs[0].Seq, defs[1].Seq)
	}
}

func TestGenerateShardDefsForFormatBinSplitsOversizeFromFreshShard(t *testing.T) {
	defs, err := GenerateShardDefsForFormat([]*File{
		{FilePath: "a.dat", FileSize: 3},
		{FilePath: "big.dat", FileSize: 25},
		{FilePath: "z.dat", FileSize: 4},
	}, 10, 1, "bin")
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 4 {
		t.Fatalf("defs = %d, want 4", len(defs))
	}
	// shard 0: small file, closed early before oversized file
	if len(defs[0].Segments) != 1 || defs[0].Segments[0].FilePath != "a.dat" ||
		defs[0].Segments[0].SegmentSize != 3 {
		t.Fatalf("shard 0 = %+v", defs[0].Segments)
	}
	// shards 1 and 2: full-size chunks of the oversized file
	for i, wantOffset := range map[int]int64{1: 0, 2: 10} {
		segs := defs[i].Segments
		if len(segs) != 1 || segs[0].FilePath != "big.dat" ||
			segs[0].FileOffset != wantOffset || segs[0].SegmentSize != 10 {
			t.Fatalf("shard %d = %+v", i, segs)
		}
	}
	// shard 3: tail of the oversized file plus a following whole small file
	last := defs[3].Segments
	if len(last) != 2 {
		t.Fatalf("shard 3 segments = %+v", last)
	}
	if last[0].FilePath != "big.dat" || last[0].FileOffset != 20 || last[0].SegmentSize != 5 {
		t.Fatalf("shard 3 first segment = %+v", last[0])
	}
	if last[1].FilePath != "z.dat" || last[1].FileOffset != 0 || last[1].SegmentSize != 4 {
		t.Fatalf("shard 3 second segment = %+v", last[1])
	}
}

func TestGenerateShardDefsForFormatBinExactMultipleOversize(t *testing.T) {
	defs, err := GenerateShardDefsForFormat([]*File{
		{FilePath: "big.dat", FileSize: 20},
	}, 10, 1, "bin")
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 {
		t.Fatalf("defs = %d, want 2", len(defs))
	}
	for i, wantOffset := range []int64{0, 10} {
		segs := defs[i].Segments
		if len(segs) != 1 || segs[0].FileOffset != wantOffset || segs[0].SegmentSize != 10 {
			t.Fatalf("shard %d = %+v", i, segs)
		}
	}
}

func TestGenerateShardDefsForFormatRejectsOversizeArchive(t *testing.T) {
	for _, format := range []string{"tar", "iso"} {
		if _, err := GenerateShardDefsForFormat([]*File{
			{FilePath: "big.dat", FileSize: 11},
		}, 10, 1, format); err == nil {
			t.Fatalf("%s: expected oversize error", format)
		}
		if _, err := GenerateShardDefsForFormat([]*File{
			{FilePath: "exact.dat", FileSize: 10},
		}, 10, 1, format); err != nil {
			t.Fatalf("%s: exact-size file should be accepted: %v", format, err)
		}
	}
}

func TestGenerateShardDefsGroupedPropagatesOversizeError(t *testing.T) {
	files := []*File{
		{FilePath: "ds/1_2_ch133.dat", FileSize: 11},
	}
	if _, err := GenerateShardDefsGrouped(files, 10, 1, "tar", `ch([0-9]+)`, 1, 0); err == nil {
		t.Fatal("expected oversize error")
	}
}
