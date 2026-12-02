#!/bin/bash
# 解包 SKA 数据
#
# Usage:
#   bash unpack.sh --dataset-db ./data/db/dataset.db --target-root ./data/unpack

set -e

PACKFS="${PACKFS_BIN:-packfs}"
"$PACKFS" shard unpack "$@"
