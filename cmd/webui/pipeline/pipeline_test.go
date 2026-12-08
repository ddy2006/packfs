package pipeline

import "testing"

func TestSpecFromParamsDataset(t *testing.T) {
	s, err := specFromParams(map[string]any{
		"type":            "dataset_pipeline",
		"root_dir":        "/data/source",
		"name":            "astro",
		"plan_file":       "/data/plan.tsv",
		"format":          "tar",
		"shard_max_bytes": int64(1024),
		"group_regex":     "ch([0-9]+)",
		"group_index":     0,
		"verify_checksum": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Type != "dataset_pipeline" || s.RootDir != "/data/source" || s.Name != "astro" {
		t.Fatalf("unexpected spec: %+v", s)
	}
	if s.Format != "tar" || s.ShardMaxBytes != 1024 || s.GroupIndex != 1 || s.PlanFile != "/data/plan.tsv" {
		t.Fatalf("unexpected dataset defaults: %+v", s)
	}
	if s.VerifyChecksum {
		t.Fatal("verify_checksum should be false")
	}
	if s.Arcset != nil {
		t.Fatalf("unexpected arcset: %+v", s.Arcset)
	}
}

func TestSpecFromParamsFull(t *testing.T) {
	s, err := specFromParams(map[string]any{
		"type":     "full_pipeline",
		"root_dir": "/data/source",
		"arcset": map[string]any{
			"name":               "arc",
			"target_root":        "/data/arc",
			"ec":                 "4+2",
			"partition_capacity": "1GiB",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.Arcset == nil {
		t.Fatal("missing arcset spec")
	}
	a := s.Arcset
	if a.Groups != 1 || a.Layout != "raid3" || a.PartitionWidth != 2 || a.SeqWidth != 3 || a.M != 2 {
		t.Fatalf("unexpected arcset defaults: %+v", a)
	}
	if a.PartitionCapacityBytes != 1<<30 {
		t.Fatalf("capacity = %d", a.PartitionCapacityBytes)
	}
}

func TestSpecFromParamsRejectsInvalid(t *testing.T) {
	cases := []map[string]any{
		{"type": "bogus", "root_dir": "/data"},
		{"type": "dataset_pipeline"},
		{"type": "full_pipeline", "root_dir": "/data"},
	}
	for i, p := range cases {
		if _, err := specFromParams(p); err == nil {
			t.Fatalf("case %d: expected error", i)
		}
	}
}
