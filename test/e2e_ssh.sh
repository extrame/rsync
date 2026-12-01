#!/bin/bash
# =============================================================================
# gosync 端到端对接测试（SSH 模式，真实 rsync 3.x 服务端）
#
# 覆盖场景：
#   push: 基础 / 嵌套目录 / 大文件 / 空文件 / 空目录 / 排序敏感目录名 /
#         增量同步 / delta 更新 / --delete / -z 压缩 / mtime 保留
#   pull: 基础 / 嵌套目录 / 大文件 / 排序敏感目录名 / 增量同步 / -z 压缩 /
#         空目录 / mtime 保留 / --delete (删除多余文件/目录/符号链接)
#
# 用法:
#   ./e2e_ssh.sh            # 使用默认目标 root@39.97.250.227:4322
#   HOST=... PORT=... USER=... ./e2e_ssh.sh
#
# 依赖: go (构建 gosync)、md5sum/md5、ssh、scp
# =============================================================================
set -u

HOST="${HOST:-39.97.250.227}"
PORT="${PORT:-4322}"
RUSER="${RUSER:-root}"
REMOTE_BASE="${REMOTE_BASE:-/tmp/gosync_e2e_$$}"

GOSYNC_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN=/tmp/gorsync_e2e_bin
PASS=0
FAIL=0
FAILED_CASES=()

log()  { echo "==> $*"; }
ok()   { PASS=$((PASS+1)); echo "  PASS: $*"; }
bad()  { FAIL=$((FAIL+1)); FAILED_CASES+=("$*"); echo "  FAIL: $*"; }

# 本地 md5（macOS 用 md5 -q，Linux 用 md5sum）
md5_of() {
  if command -v md5sum >/dev/null 2>&1; then md5sum "$1" | awk '{print $1}';
  else md5 -q "$1"; fi
}

# 递归生成 md5 清单（相对路径 + hash，排序后对比）
manifest() {
  (cd "$1" && find . -type f | LC_ALL=C sort | while read -r f; do
    echo "$f $(md5_of "$f")"
  done)
}

mtime_of() { stat -f %m "$1" 2>/dev/null || stat -c %Y "$1"; }

build() {
  log "building gosync..."
  (cd "$GOSYNC_DIR" && go build -o "$BIN" ./cmd/rsync) || { echo "BUILD FAILED"; exit 1; }
}

remote() { ssh -p "$PORT" "$RUSER@$HOST" "$@"; }

cleanup_remote() { remote "rm -rf $REMOTE_BASE" >/dev/null 2>&1; }
cleanup_local()  { rm -rf /tmp/gosync_e2e_local_$$; }

check_md5() { # $1=描述 $2=本地目录 $3=远端目录
  local desc="$1" ldir="$2" rdir="$3"
  local m1 m2
  m1="$(manifest "$ldir")"
  m2="$(remote "cd $rdir && find . -type f | LC_ALL=C sort | while read -r f; do echo \"\$f \$(md5sum \$f | awk '{print \$1}')\"; done")"
  if [ "$m1" = "$m2" ] && [ -n "$m1" ]; then ok "$desc (md5 一致, $(echo "$m1" | wc -l | tr -d ' ') 个文件)"
  else bad "$desc (md5 不一致)"; echo "--- local ---"; echo "$m1"; echo "--- remote ---"; echo "$m2"; fi
}

# -----------------------------------------------------------------------------
# 构建测试目录
# -----------------------------------------------------------------------------
make_src() { # $1=路径 $2=是否含大文件
  local d="$1" big="$2"
  rm -rf "$d"; mkdir -p "$d/aaa_dir" "$d/zzz_dir/sub"
  printf 'hello world\n'          > "$d/t.txt"
  printf 'file-in-aaa\n'          > "$d/aaa_dir/f.txt"
  printf 'nested leaf\n'          > "$d/zzz_dir/sub/leaf.txt"
  printf ''                       > "$d/empty.txt"
  mkdir "$d/emptydir"
  # 排序敏感：目录名排序在文件前的场景（f_name_cmp 中目录排在文件后）
  printf 'zz\n'                   > "$d/aaa_dir/zzz_file"
  if [ "$big" = "big" ]; then
    head -c 52428800 /dev/urandom > "$d/aaa_dir/big.bin"
  fi
}

# =============================================================================
log "===== gosync e2e (target: $RUSER@$HOST:$PORT, remote base: $REMOTE_BASE) ====="
build
cleanup_remote
cleanup_local
trap 'cleanup_remote; cleanup_local' EXIT

# -----------------------------------------------------------------------------
log "PUSH-1: 基础 + 嵌套 + 空文件 + 空目录 + 排序敏感目录名"
make_src /tmp/gosync_e2e_local_$$/src normal
remote "mkdir -p $REMOTE_BASE/push1"
"$BIN" -r /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/push1/" >/dev/null 2>&1 \
  && check_md5 "PUSH-1" /tmp/gosync_e2e_local_$$/src "$REMOTE_BASE/push1" \
  || bad "PUSH-1 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PUSH-2: 50MB 大文件"
make_src /tmp/gosync_e2e_local_$$/src2 big
remote "mkdir -p $REMOTE_BASE/push2"
"$BIN" -r /tmp/gosync_e2e_local_$$/src2/ "$RUSER@$HOST:$REMOTE_BASE/push2/" >/dev/null 2>&1 \
  && check_md5 "PUSH-2 (50MB)" /tmp/gosync_e2e_local_$$/src2 "$REMOTE_BASE/push2" \
  || bad "PUSH-2 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PUSH-3: 增量同步 + delta 更新（修改大文件中段）"
printf 'APPENDED DATA\n' >> /tmp/gosync_e2e_local_$$/src2/t.txt
head -c 200000 /dev/urandom >> /tmp/gosync_e2e_local_$$/src2/aaa_dir/big.bin
"$BIN" -r /tmp/gosync_e2e_local_$$/src2/ "$RUSER@$HOST:$REMOTE_BASE/push2/" >/dev/null 2>&1 \
  && check_md5 "PUSH-3 (增量+delta)" /tmp/gosync_e2e_local_$$/src2 "$REMOTE_BASE/push2" \
  || bad "PUSH-3 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PUSH-4: --delete（本地删除文件后同步）"
rm /tmp/gosync_e2e_local_$$/src2/t.txt
"$BIN" -r --delete /tmp/gosync_e2e_local_$$/src2/ "$RUSER@$HOST:$REMOTE_BASE/push2/" >/dev/null 2>&1 \
  && check_md5 "PUSH-4 (--delete)" /tmp/gosync_e2e_local_$$/src2 "$REMOTE_BASE/push2" \
  || bad "PUSH-4 (gorsync 退出失败)"
remote "test ! -f $REMOTE_BASE/push2/t.txt" \
  && ok "PUSH-4 远端 t.txt 已被删除" || bad "PUSH-4 远端 t.txt 仍存在"

# -----------------------------------------------------------------------------
log "PUSH-5: -z 压缩"
remote "mkdir -p $REMOTE_BASE/push5"
"$BIN" -r -z /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/push5/" >/dev/null 2>&1 \
  && check_md5 "PUSH-5 (-z)" /tmp/gosync_e2e_local_$$/src "$REMOTE_BASE/push5" \
  || bad "PUSH-5 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PUSH-6: mtime 保留"
local_m="$(mtime_of /tmp/gosync_e2e_local_$$/src/t.txt)"
remote_m="$(remote "stat -c %Y $REMOTE_BASE/push1/t.txt")"
if [ "$local_m" = "$remote_m" ]; then ok "PUSH-6 mtime 保留 ($local_m)"; else bad "PUSH-6 mtime 不一致 local=$local_m remote=$remote_m"; fi

# -----------------------------------------------------------------------------
log "PUSH-7: 符号链接保留（-a 含 -l，链接目标字符串校验）"
rm -rf /tmp/gosync_e2e_local_$$/symsrc
mkdir -p /tmp/gosync_e2e_local_$$/symsrc/sub
printf 'symlink target\n' > /tmp/gosync_e2e_local_$$/symsrc/target.txt
ln -s target.txt /tmp/gosync_e2e_local_$$/symsrc/link.txt
ln -s ../target.txt /tmp/gosync_e2e_local_$$/symsrc/sub/rel-link.txt
remote "rm -rf $REMOTE_BASE/push7 && mkdir -p $REMOTE_BASE/push7"
"$BIN" -a /tmp/gosync_e2e_local_$$/symsrc/ "$RUSER@$HOST:$REMOTE_BASE/push7/" >/dev/null 2>&1 \
  && check_md5 "PUSH-7 (-a 普通文件)" /tmp/gosync_e2e_local_$$/symsrc "$REMOTE_BASE/push7" \
  || bad "PUSH-7 (gorsync 退出失败)"
r_l1="$(remote "readlink $REMOTE_BASE/push7/link.txt" 2>/dev/null)"
r_l2="$(remote "readlink $REMOTE_BASE/push7/sub/rel-link.txt" 2>/dev/null)"
if [ "$r_l1" = "target.txt" ] && [ "$r_l2" = "../target.txt" ]; then
  ok "PUSH-7 符号链接目标一致 ($r_l1 / $r_l2)"
else
  bad "PUSH-7 符号链接目标不一致 local=(target.txt, ../target.txt) remote=($r_l1, $r_l2)"
fi

# -----------------------------------------------------------------------------
log "PULL-1: 基础 + 嵌套 + 空目录 + 排序敏感目录名"
remote "rm -rf $REMOTE_BASE/dst1 && mkdir -p $REMOTE_BASE/dst1/aaa_dir $REMOTE_BASE/dst1/zzz_dir/sub $REMOTE_BASE/dst1/emptydir && printf 'pull-a\n' > $REMOTE_BASE/dst1/a.txt && head -c 1048576 /dev/urandom > $REMOTE_BASE/dst1/aaa_dir/big.bin && printf 'leaf\n' > $REMOTE_BASE/dst1/zzz_dir/sub/leaf.txt && printf 'zz\n' > $REMOTE_BASE/dst1/aaa_dir/zzz_file"
rm -rf /tmp/gosync_e2e_local_$$/pull1
"$BIN" -r "$RUSER@$HOST:$REMOTE_BASE/dst1/" /tmp/gosync_e2e_local_$$/pull1/ >/dev/null 2>&1 \
  && { check_md5 "PULL-1" /tmp/gosync_e2e_local_$$/pull1 "$REMOTE_BASE/dst1"
       [ -d /tmp/gosync_e2e_local_$$/pull1/emptydir ] && ok "PULL-1 空目录已创建" || bad "PULL-1 空目录缺失"; } \
  || bad "PULL-1 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PULL-2: 8MB 大文件（注：服务器出带宽 ~2.3Mbps，更大文件用 PUSH-2 覆盖上传路径）"
remote "rm -rf $REMOTE_BASE/dst2 && mkdir -p $REMOTE_BASE/dst2 && head -c 8388608 /dev/urandom > $REMOTE_BASE/dst2/big.bin"
rm -rf /tmp/gosync_e2e_local_$$/pull2
"$BIN" -r "$RUSER@$HOST:$REMOTE_BASE/dst2/" /tmp/gosync_e2e_local_$$/pull2/ >/dev/null 2>&1 \
  && check_md5 "PULL-2 (8MB)" /tmp/gosync_e2e_local_$$/pull2 "$REMOTE_BASE/dst2" \
  || bad "PULL-2 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PULL-3: 增量同步（basis 命中，delta 传输）"
remote "printf 'MORE\n' >> $REMOTE_BASE/dst2/big.bin && printf 'upd\n' > $REMOTE_BASE/dst2/a.txt"
"$BIN" -r "$RUSER@$HOST:$REMOTE_BASE/dst2/" /tmp/gosync_e2e_local_$$/pull2/ >/dev/null 2>&1 \
  && check_md5 "PULL-3 (增量)" /tmp/gosync_e2e_local_$$/pull2 "$REMOTE_BASE/dst2" \
  || bad "PULL-3 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PULL-4: -z 压缩"
rm -rf /tmp/gosync_e2e_local_$$/pull4
"$BIN" -r -z "$RUSER@$HOST:$REMOTE_BASE/dst1/" /tmp/gosync_e2e_local_$$/pull4/ >/dev/null 2>&1 \
  && check_md5 "PULL-4 (-z)" /tmp/gosync_e2e_local_$$/pull4 "$REMOTE_BASE/dst1" \
  || bad "PULL-4 (gorsync 退出失败)"

# -----------------------------------------------------------------------------
log "PULL-5: mtime 保留"
lm="$(mtime_of /tmp/gosync_e2e_local_$$/pull1/a.txt)"
rm="$(remote "stat -c %Y $REMOTE_BASE/dst1/a.txt")"
if [ "$lm" = "$rm" ]; then ok "PULL-5 mtime 保留 ($lm)"; else bad "PULL-5 mtime 不一致 local=$lm remote=$rm"; fi

# -----------------------------------------------------------------------------
log "PULL-6: --delete 删除本地多余文件/目录/符号链接"
remote "rm -rf $REMOTE_BASE/dst_del && mkdir -p $REMOTE_BASE/dst_del/sub && printf 'a\n' > $REMOTE_BASE/dst_del/a.txt && printf 'k\n' > $REMOTE_BASE/dst_del/sub/keep.txt && ln -sf a.txt $REMOTE_BASE/dst_del/link.txt"
rm -rf /tmp/gosync_e2e_local_$$/pull6
mkdir -p /tmp/gosync_e2e_local_$$/pull6/olddir
printf 'old\n' > /tmp/gosync_e2e_local_$$/pull6/extra.txt
printf 'old\n' > /tmp/gosync_e2e_local_$$/pull6/olddir/o.txt
ln -sf nowhere /tmp/gosync_e2e_local_$$/pull6/badlink
"$BIN" -a --delete --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/dst_del/" /tmp/gosync_e2e_local_$$/pull6/ >/tmp/e2e_pull6.out 2>/tmp/e2e_pull6.err
p6ec=$?
p6leftovers=0
for p in extra.txt olddir badlink; do
  [ -e "/tmp/gosync_e2e_local_$$/pull6/$p" ] || [ -L "/tmp/gosync_e2e_local_$$/pull6/$p" ] && p6leftovers=$((p6leftovers+1))
done
p6c12="$(grep -c 'code 12\|rsync error' /tmp/e2e_pull6.err)"
if [ "$p6ec" = "0" ] && [ "$p6leftovers" = "0" ] && [ "$p6c12" = "0" ]; then
  ok "PULL-6 --delete (多余项已删, exit=0, 无 code 12)"
else
  bad "PULL-6 --delete (exit=$p6ec, 残留=$p6leftovers, code12=$p6c12)"
  cat /tmp/e2e_pull6.err | head -20
fi
check_md5 "PULL-6 内容一致" /tmp/gosync_e2e_local_$$/pull6 "$REMOTE_BASE/dst_del"
p6link="$(readlink /tmp/gosync_e2e_local_$$/pull6/link.txt 2>/dev/null)"
[ "$p6link" = "a.txt" ] && ok "PULL-6 符号链接目标一致" || bad "PULL-6 符号链接目标不一致 ($p6link)"

# -----------------------------------------------------------------------------
log "DRYRUN-1: --dry-run 不产生传输"
remote "rm -rf $REMOTE_BASE/dst3 && mkdir -p $REMOTE_BASE/dst3"
"$BIN" -r -n /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/dst3/" >/dev/null 2>&1
n="$(remote "find $REMOTE_BASE/dst3 -type f | wc -l")"
if [ "$n" = "0" ]; then ok "DRYRUN-1 远端为空"; else bad "DRYRUN-1 远端出现 $n 个文件"; fi

# =============================================================================
echo ""
log "===== 结果: PASS=$PASS FAIL=$FAIL ====="
if [ "$FAIL" -gt 0 ]; then
  printf '  失败用例:\n'; printf '    - %s\n' "${FAILED_CASES[@]}"
  exit 1
fi
exit 0
