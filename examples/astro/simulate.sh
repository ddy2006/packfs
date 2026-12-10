#!/bin/bash
# 根据 dataset def 生成仿真数据文件；每次重建 <DATA_ROOT>/dat/<dataset>/
# Usage: DATA_ROOT=./data bash simulate.sh [def-file]

set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DEF="${1:-$SCRIPT_DIR/dataset-1.def}"
DAT_ROOT="${DATA_ROOT:-./data}"

START=$SECONDS
python3 - "$DEF" "$DAT_ROOT/dat" << 'PYEOF'
import sys, os, shutil

def_file, data_root = sys.argv[1], sys.argv[2]

config = {}
with open(def_file) as f:
    for line in f:
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        if ':' in line:
            k, v = line.split(':', 1)
            k, v = k.strip(), v.strip().strip('"')
            if v.isdigit():
                v = int(v)
            config[k] = v

name = str(config['name'])
start_ts = config['start_ts']
end_ts = config['end_ts']
ch_start = config['ch_start']
ch_end = config['ch_end']
file_bytes = config.get('file_bytes', 1024)

data = os.urandom(file_bytes)
base = os.path.join(data_root, name)
if os.path.isdir(base):
    shutil.rmtree(base)
os.makedirs(base, exist_ok=True)

total = 0
print(f"Dataset : {name}")
print(f"Time    : {start_ts} - {end_ts}")
print(f"Channels: {ch_start} - {ch_end}")
print(f"File size: {file_bytes} bytes")

for ch in range(ch_start, ch_end + 1):
    count = 0
    for ts in range(start_ts, end_ts + 1):
        fname = f"{name}/{name}_{ts}_ch{ch}.dat"
        with open(os.path.join(data_root, fname), 'wb') as f:
            f.write(data)
        total += 1
        count += 1
    print(f"  ch{ch}: {count} files")

print(f"Total: {total} files in {base}")
PYEOF
echo "time=${SECONDS}s"
