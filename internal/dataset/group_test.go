package dataset

import "testing"

func TestGenerateShardDefsGrouped(t *testing.T) {
	files := []*File{
		{FilePath: "ds/1_2_ch133.dat", FileSize: 10},
		{FilePath: "ds/2_3_ch133.dat", FileSize: 10},
		{FilePath: "ds/3_4_ch133.dat", FileSize: 10},
		{FilePath: "ds/1_2_ch134.dat", FileSize: 10},
		{FilePath: "ds/2_3_ch134.dat", FileSize: 10},
	}
	defs, err := GenerateShardDefsGrouped(files, 0, 1, "tar", `ch([0-9]+)`, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 3 {
		t.Fatalf("defs=%d, want 3", len(defs))
	}
	if defs[0].Seq != 0 || defs[1].Seq != 1 || defs[2].Seq != 2 {
		t.Fatalf("seqs: %d %d %d", defs[0].Seq, defs[1].Seq, defs[2].Seq)
	}
	if len(defs[0].Segments) != 2 || len(defs[1].Segments) != 1 || len(defs[2].Segments) != 2 {
		t.Fatalf("group sizes: %d %d %d",
			len(defs[0].Segments), len(defs[1].Segments), len(defs[2].Segments))
	}
}
