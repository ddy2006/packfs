#!/usr/bin/env python3
"""Generate an astro packfs plan.tsv from dataset.def and source files."""

import argparse
import os
import re
import sys


def load_def(path):
    config = {}
    with open(path) as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            if ":" in line:
                key, value = line.split(":", 1)
                key = key.strip()
                value = value.strip().strip('"')
                if value.isdigit():
                    value = int(value)
                config[key] = value
    return config


def shard_ext(fmt, compress):
    if compress == "zstd":
        return f".{fmt}.zst"
    if compress == "xz":
        return f".{fmt}.xz"
    return f".{fmt}"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--def", dest="def_file", default="dataset.def", help="dataset.def path")
    parser.add_argument("--root-dir", required=True, help="directory containing <dataset>/")
    parser.add_argument("--output", required=True, help="output plan.tsv")
    args = parser.parse_args()

    config = load_def(args.def_file)
    name = str(config["name"])
    group_size = int(config.get("group_size", 40))
    fmt = str(config.get("format", "tar"))
    compress = str(config.get("compress", ""))
    ext = shard_ext(fmt, compress)

    root = os.path.abspath(args.root_dir)
    dataset_dir = os.path.join(root, name)
    if not os.path.isdir(dataset_dir):
        sys.exit(f"dataset directory not found: {dataset_dir}")

    pattern = re.compile("^" + re.escape(name) + r"_([0-9]+)_ch([0-9]+)\.dat$")
    groups = {}
    for entry in os.scandir(dataset_dir):
        if not entry.is_file():
            continue
        match = pattern.match(entry.name)
        if not match:
            sys.exit(f"unexpected source file: {entry.name}")
        ts = int(match.group(1))
        channel = int(match.group(2))
        groups.setdefault(channel, []).append((ts, entry.name))

    if not groups:
        sys.exit(f"no source files in {dataset_dir}")

    if group_size <= 0:
        group_size = max(len(files) for files in groups.values())

    rows = []
    for channel in sorted(groups):
        files = sorted(groups[channel], key=lambda item: item[0])
        for i in range(1, len(files)):
            if files[i][0] == files[i - 1][0]:
                sys.exit(f"duplicate timestamp {files[i][0]} in channel {channel}")
        for start in range(0, len(files), group_size):
            chunk = files[start:start + group_size]
            start_ts = chunk[0][0]
            end_ts = chunk[-1][0]
            shard_name = f"{start_ts}_{end_ts}_ch{channel}{ext}"
            for _, filename in chunk:
                rows.append("\t".join([shard_name, f"{name}/{filename}", "0", "0"]))

    out_dir = os.path.dirname(os.path.abspath(args.output))
    os.makedirs(out_dir, exist_ok=True)
    tmp = args.output + ".tmp"
    with open(tmp, "w") as f:
        f.write("# packfs-plan v1\n")
        f.write("shard_name\tfile_path\toffset\tsize\n")
        for row in rows:
            f.write(row + "\n")
    os.replace(tmp, args.output)

    shard_count = len({row.split("\t", 1)[0] for row in rows})
    print(f"plan: {args.output}")
    print(f"files: {len(rows)} shards: {shard_count}")


if __name__ == "__main__":
    main()
