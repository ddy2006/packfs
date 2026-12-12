package validate

import (
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/location"
)

func intPtr(v int) *int { return &v }

func strPtr(v string) *string { return &v }

func writeData(t *testing.T, dir, name string, data []byte) (string, string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path, fmt.Sprintf("%x", checksum.Sum256(data))
}

func stripeFixture(t *testing.T, k, m int) (*checker, []string) {
	t.Helper()
	dir := t.TempDir()
	c := &checker{arcsetID: 1, meta: stripeMeta{k: k, m: m}}
	dataPaths := make([]string, k)
	for pos := 0; pos < k; pos++ {
		data := []byte(fmt.Sprintf("data-%d", pos))
		path, sum := writeData(t, dir, fmt.Sprintf("d%d", pos), data)
		dataPaths[pos] = path
		group, stripe, p := 0, 0, pos
		c.rows = append(c.rows, &arcset.ShardRow{
			GroupNo: &group, StripeSeq: &stripe, Pos: &p,
			Type: "DATA", FilePath: fmt.Sprintf("d%d", pos),
			FileSize: int64(len(data)), Checksum: strPtr(sum),
		})
		c.resolved = append(c.resolved, pathAt(group, stripe, pos, "DATA", int64(len(data)), sum, path))
	}
	for pos := k; pos < k+m; pos++ {
		group, stripe, p := 0, 0, pos
		c.rows = append(c.rows, &arcset.ShardRow{
			GroupNo: &group, StripeSeq: &stripe, Pos: &p,
			Type: "EC", FilePath: fmt.Sprintf("e%d", pos-k),
			FileSize: 1024, Checksum: strPtr("ec-checksum"),
		})
	}
	return c, dataPaths
}

func pathAt(group, stripe, pos int, typ string, size int64, sum, path string) location.ShardPath {
	return location.ShardPath{
		GroupNo: group, StripeSeq: stripe, Pos: pos, Type: typ,
		LogicalPath: fmt.Sprintf("%s-%d", typ, pos), FileSize: size, Checksum: sum,
		Replicas: []location.ReplicaPath{{Kind: "global", State: "online", Path: path}},
	}
}

func TestCheckStripePassesWithoutReadingEC(t *testing.T) {
	c, _ := stripeFixture(t, 4, 2)
	// EC rows intentionally have no resolved paths. DATA-only validation must
	// not try to read or resolve them.
	report := c.check(0, 0)
	if report.Failed != 0 {
		t.Fatalf("valid stripe failed: %+v", report)
	}
	if report.DataShards != 4 {
		t.Fatalf("data_shards=%d, want 4", report.DataShards)
	}
}

func TestCheckStripeReportsSHAFailure(t *testing.T) {
	c, paths := stripeFixture(t, 4, 2)
	if err := os.WriteFile(paths[1], []byte("mutated"), 0644); err != nil {
		t.Fatal(err)
	}
	report := c.check(0, 0)
	if report.Failed != 1 || len(report.Failures) != 1 {
		t.Fatalf("failed=%d failures=%+v, want 1", report.Failed, report.Failures)
	}
	if report.Failures[0].Pos != 1 || report.Failures[0].Status != "no_usable_replica" {
		t.Fatalf("unexpected failure: %+v", report.Failures[0])
	}
}

func TestCheckStripeSkipsMissingPosition(t *testing.T) {
	c, _ := stripeFixture(t, 4, 2)
	c.rows = c.rows[:3]
	report := c.check(0, 0)
	if report.Failed != 0 || len(report.Failures) != 0 {
		t.Fatalf("open stripe should only validate existing shards: %+v", report)
	}
}

func TestCheckStripePADMustBeZero(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pad")
	if err := os.WriteFile(path, []byte("not-empty"), 0644); err != nil {
		t.Fatal(err)
	}
	group, stripe, pos := 0, 0, 0
	c := &checker{arcsetID: 1, meta: stripeMeta{k: 1, m: 2}}
	c.rows = []*arcset.ShardRow{{
		GroupNo: &group, StripeSeq: &stripe, Pos: &pos,
		Type: "PAD", FilePath: "pad",
	}}
	c.resolved = []location.ShardPath{pathAt(group, stripe, pos, "PAD", 0, "", path)}
	report := c.check(0, 0)
	if report.Failed != 1 || report.Failures[0].Status != "no_usable_replica" {
		t.Fatalf("non-zero PAD should fail: %+v", report)
	}
}

func TestRunArcsetStripeKeys(t *testing.T) {
	rows := []*arcset.ShardRow{
		{GroupNo: intPtr(1), StripeSeq: intPtr(2)},
		{GroupNo: intPtr(0), StripeSeq: intPtr(5)},
		{GroupNo: intPtr(0), StripeSeq: intPtr(5)},
		{GroupNo: intPtr(0), StripeSeq: intPtr(1)},
	}
	keys := stripeKeys(rows)
	want := []stripeKey{{0, 1}, {0, 5}, {1, 2}}
	if len(keys) != len(want) {
		t.Fatalf("keys=%+v, want %+v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys=%+v, want %+v", keys, want)
		}
	}
}
