package datasetops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
)

func writePlan(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plan.tsv")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParsePlanFile(t *testing.T) {
	files := []*dataset.File{
		{FilePath: "1177938016/1177938016_1177940019_ch133.dat", FileSize: 10},
		{FilePath: "1177938016/1177938016_1177940020_ch133.dat", FileSize: 20},
	}
	path := writePlan(t, `# packfs-plan v1
shard_name	file_path	offset	size
1177940019_1177940020_ch133.tar.zst	1177938016/1177938016_1177940019_ch133.dat	0	0
1177940019_1177940020_ch133.tar.zst	1177938016/1177938016_1177940020_ch133.dat	0	0
`)
	shards, err := parsePlanFile(path, files, "tar", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || shards[0].Name != "1177940019_1177940020_ch133.tar.zst" {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	if len(shards[0].Segments) != 2 {
		t.Fatalf("segments = %d", len(shards[0].Segments))
	}
}

func TestParsePlanFileSplitCoverage(t *testing.T) {
	files := []*dataset.File{{FilePath: "a.dat", FileSize: 10}}
	path := writePlan(t, `# packfs-plan v1
shard_name	file_path	offset	size
first.tar	a.dat	0	4
second.tar	a.dat	4	6
`)
	shards, err := parsePlanFile(path, files, "bin", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 2 {
		t.Fatalf("shards = %d", len(shards))
	}
}

func TestParsePlanFileRejectsInvalid(t *testing.T) {
	files := []*dataset.File{
		{FilePath: "a.dat", FileSize: 10},
		{FilePath: "b.dat", FileSize: 20},
	}
	cases := []string{
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t0\n",
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t5\t10\n",
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t0\nx\ta.dat\t0\t0\n",
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t0\nx\tb.dat\t0\t21\n",
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t5\nx\tb.dat\t0\t0\n",
		"# packfs-plan v1\nshard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t9223372036854775807\nx\tb.dat\t0\t0\n",
		"shard_name\tfile_path\toffset\tsize\nx\ta.dat\t0\t0\n",
	}
	for i, content := range cases {
		if _, err := parsePlanFile(writePlan(t, content), files, "bin", 1<<20); err == nil {
			t.Fatalf("case %d: expected error", i)
		}
	}
}

func TestParsePlanFileRejectsShardOversize(t *testing.T) {
	files := []*dataset.File{
		{FilePath: "a.dat", FileSize: 10},
		{FilePath: "b.dat", FileSize: 10},
	}
	path := writePlan(t, `# packfs-plan v1
shard_name	file_path	offset	size
x	a.dat	0	0
x	b.dat	0	0
`)
	if _, err := parsePlanFile(path, files, "bin", 15); err == nil {
		t.Fatal("expected shard size error")
	}
}

func TestParsePlanFileRejectsNonContiguousShard(t *testing.T) {
	files := []*dataset.File{{FilePath: "a.dat", FileSize: 10}}
	path := writePlan(t, `# packfs-plan v1
shard_name	file_path	offset	size
x	a.dat	0	4
y	a.dat	4	6
x	a.dat	0	4
`)
	if _, err := parsePlanFile(path, files, "bin", 1<<20); err == nil {
		t.Fatal("expected non-contiguous shard error")
	}
}

func TestParsePlanFileRejectsArchiveSplit(t *testing.T) {
	files := []*dataset.File{{FilePath: "a.dat", FileSize: 10}}
	path := writePlan(t, `# packfs-plan v1
shard_name	file_path	offset	size
first.tar	a.dat	0	4
second.tar	a.dat	4	6
`)
	if _, err := parsePlanFile(path, files, "tar", 1<<20); err == nil {
		t.Fatal("expected tar split error")
	}
}
