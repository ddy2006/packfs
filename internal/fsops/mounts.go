package fsops

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const sourcePrefix = "packfs:"

// MountInfo is one packfs entry from the local OS mount table.
type MountInfo struct {
	MountPoint string `json:"mount_point"`
	Source     string `json:"source"`
	FSType     string `json:"fstype"`
	Type       string `json:"type"`
	Target     string `json:"target"`
}

// ListMounts returns packfs mounts visible in the local OS mount table.
func ListMounts() ([]MountInfo, error) {
	if data, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		return parseMountInfo(data), nil
	}
	out, err := exec.Command("mount").Output()
	if err != nil {
		return nil, fmt.Errorf("read OS mount table: %w", err)
	}
	return parseMountOutput(out), nil
}

// IsMounted reports whether mountPoint is a packfs mount in the local table.
func IsMounted(mountPoint string) (bool, error) {
	target := filepath.Clean(mountPoint)
	mounts, err := ListMounts()
	if err != nil {
		return false, err
	}
	for _, m := range mounts {
		if filepath.Clean(m.MountPoint) == target {
			return true, nil
		}
	}
	return false, nil
}

// Unmount verifies that mountPoint is a packfs mount, then unmounts it with
// fusermount3, fusermount, or umount (in that order).
func Unmount(mountPoint string) error {
	target := filepath.Clean(mountPoint)
	mounts, err := ListMounts()
	if err != nil {
		return err
	}
	found := false
	for _, m := range mounts {
		if filepath.Clean(m.MountPoint) == target {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("%s is not a packfs mount", target)
	}

	var lastErr error
	if _, err := exec.LookPath("fusermount3"); err == nil {
		if out, err := exec.Command("fusermount3", "-u", target).CombinedOutput(); err == nil {
			return nil
		} else {
			lastErr = fmt.Errorf("fusermount3: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if _, err := exec.LookPath("fusermount"); err == nil {
		if out, err := exec.Command("fusermount", "-u", target).CombinedOutput(); err == nil {
			return nil
		} else {
			lastErr = fmt.Errorf("fusermount: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := exec.Command("umount", target).CombinedOutput(); err != nil {
		if lastErr != nil {
			return fmt.Errorf("%v; umount: %w: %s", lastErr, err, strings.TrimSpace(string(out)))
		}
		return fmt.Errorf("umount: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func parseMountInfo(data []byte) []MountInfo {
	out := make([]MountInfo, 0)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 7 {
			continue
		}
		sep := -1
		for i, field := range fields {
			if field == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(fields) {
			continue
		}
		info := MountInfo{
			MountPoint: unescapeMountPath(fields[4]),
			FSType:     fields[sep+1],
			Source:     unescapeMountPath(fields[sep+2]),
		}
		info.Type, info.Target = parsePackfsSource(info.Source)
		if info.Type == "" {
			continue
		}
		out = append(out, info)
	}
	return out
}

func parseMountOutput(data []byte) []MountInfo {
	out := make([]MountInfo, 0)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		on := strings.Index(line, " on ")
		if on <= 0 {
			continue
		}
		source := strings.TrimSpace(line[:on])
		rest := line[on+4:]
		paren := strings.LastIndex(rest, " (")
		if paren <= 0 {
			continue
		}
		mountPoint := unescapeMountPath(rest[:paren])
		source = unescapeMountPath(source)
		info := MountInfo{
			MountPoint: mountPoint,
			Source:     source,
			FSType:     parseMountType(rest[paren+2:]),
		}
		info.Type, info.Target = parsePackfsSource(source)
		if info.Type == "" {
			continue
		}
		out = append(out, info)
	}
	return out
}

func parseMountType(rest string) string {
	rest = strings.TrimPrefix(rest, "(")
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = rest[:comma]
	}
	return strings.TrimSpace(strings.TrimSuffix(rest, ")"))
}

func parsePackfsSource(source string) (typ, target string) {
	if target, ok := strings.CutPrefix(source, sourcePrefix+"dataset:"); ok {
		return "dataset", target
	}
	if target, ok := strings.CutPrefix(source, sourcePrefix+"arcset:"); ok {
		return "arcset", target
	}
	// Compatible with mounts created by the previous implementation.
	if source == "packfs" {
		return "packfs", ""
	}
	return "", ""
}

func unescapeMountPath(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+3 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		oct, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			b.WriteByte(s[i])
			continue
		}
		b.WriteByte(byte(oct))
		i += 3
	}
	return b.String()
}
