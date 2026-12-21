package dataset

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
)

// GenerateShardDefsGrouped groups files by a regex capture, then applies the
// normal shard_max_bytes splitting within each group. groupSize > 0 also caps
// the number of files per shard.
func GenerateShardDefsGrouped(files []*File, shardMaxBytes int64, datasetID int,
	format, groupRegex string, groupIndex, groupSize int) ([]ShardDef, error) {
	re, err := regexp.Compile(groupRegex)
	if err != nil {
		return nil, fmt.Errorf("invalid group regex %q: %w", groupRegex, err)
	}
	if groupIndex == 0 {
		groupIndex = 1
	}
	groups := map[string][]*File{}
	for _, f := range files {
		m := re.FindStringSubmatch(f.FilePath)
		if len(m) <= groupIndex {
			return nil, fmt.Errorf("file %s does not match group regex %q", f.FilePath, groupRegex)
		}
		key := m[groupIndex]
		groups[key] = append(groups[key], f)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return naturalLess(keys[i], keys[j]) })

	var out []ShardDef
	for _, key := range keys {
		group := groups[key]
		sort.SliceStable(group, func(i, j int) bool { return group[i].FilePath < group[j].FilePath })
		batchSize := len(group)
		if groupSize > 0 && groupSize < batchSize {
			batchSize = groupSize
		}
		for start := 0; start < len(group); start += batchSize {
			end := start + batchSize
			if end > len(group) {
				end = len(group)
			}
			defs, err := GenerateShardDefsForFormat(group[start:end], shardMaxBytes, datasetID, format)
			if err != nil {
				return nil, err
			}
			out = append(out, defs...)
		}
	}
	for i := range out {
		out[i].Seq = i
	}
	return out, nil
}

func naturalLess(a, b string) bool {
	ai, aerr := strconv.Atoi(a)
	bi, berr := strconv.Atoi(b)
	if aerr == nil && berr == nil {
		return ai < bi
	}
	return a < b
}
