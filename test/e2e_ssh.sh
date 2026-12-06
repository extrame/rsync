#!/bin/bash
# =============================================================================
# gosync 端到端对接测试（SSH 模式，真实 rsync 3.x 服务端）
#
# 覆盖场景：
#   push: 基础 / 嵌套目录 / 大文件 / 空文件 / 空目录 / 排序敏感目录名 /
#         增量同步 / delta 更新 / --delete / -z 压缩 / mtime 保留 /
#         -p/-o/-g 元数据落盘（chmod/chown）/ --backup 默认 ~ 后缀 /
#         --filter/--exclude 保序过滤 / --delete --exclude 保护 / --delete-excluded /
#         -H 硬链接首同步 + 增量重链 / -D 设备/特殊文件 / -X 扩展属性 /
#         单文件 push（-> 目录 / -> 具体文件名 / --bwlimit / --inplace）
#   pull: 基础 / 嵌套目录 / 大文件 / 排序敏感目录名 / 增量同步 / -z 压缩 /
#         空目录 / mtime 保留 / --delete (删除多余文件/目录/符号链接) /
#         -p/-o/-g 元数据落盘（chmod；chown 非 root best-effort） /
#         --backup ~ 后缀 / --backup-dir + --delete（删除项进备份目录） /
#         --exclude（socket 规则）/ --delete --exclude 本地保护 /
#         -H 硬链接落地 + 增量重链 / -D fifo 落地 / -X 扩展属性 / -A ACL wire 解析
#
# 用法:
#   ./e2e_ssh.sh            # 使用 test/.e2e_target.sh（本地私有配置，不入库）
#   HOST=... PORT=... USER=... ./e2e_ssh.sh
#
# 依赖: go (构建 gosync)、md5sum/md5、ssh、scp
# =============================================================================
set -u

# 测试目标优先级：环境变量 > test/.e2e_target.sh（本地私有配置，不入库）> 报错退出。
# 把真实服务器信息写进本地配置文件（见下方提示），不要提交到仓库。
TARGET_FILE="$(cd "$(dirname "$0")" && pwd)/.e2e_target.sh"
if [ -f "$TARGET_FILE" ]; then
  # shellcheck disable=SC1090
  . "$TARGET_FILE"
fi
if [ -z "${HOST:-}" ]; then
  echo "错误: 未指定测试目标。请创建 test/.e2e_target.sh（内容如 HOST=1.2.3.4 PORT=22 RUSER=root），或用环境变量: HOST=... PORT=... USER=... $0"
  exit 1
fi
REMOTE_BASE="${REMOTE_BASE:-/tmp/gosync_e2e_$$}"

GOSYNC_DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN=/tmp/gorsync_e2e_bin
PASS=0
FAIL=0
FAILED_CASES=()

log()  { echo "==> $*"; }
ok()   { PASS=$((PASS+1)); echo "  PASS: $*"; }
bad()  { FAIL=$((FAIL+1)); FAILED_CASES+=("$*"); echo "  FAIL: $*"; }

# 校验 --stats 输出的 Matched data > 0（delta 生效防线：防块 strong checksum
# 退化导致 Matched 恒为 0、增量传输静默变全量的复发，见 v0.4.1 修复记录）
check_delta() {
  local label="$1" stats_out="$2" matched
  matched=$(printf '%s\n' "$stats_out" | sed -n 's/^Matched data: \([0-9,]*\) bytes.*/\1/p' | tr -d ',')
  if [ -n "$matched" ] && [ "$matched" -gt 0 ]; then
    ok "$label delta Matched=${matched} bytes"
  else
    bad "$label delta Matched=0（应为正数，delta 疑似退化为全量传输）"
  fi
}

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
mode_of()  { stat -f %Lp "$1" 2>/dev/null || stat -c %a "$1"; }
uid_of()   { stat -f %u "$1" 2>/dev/null || stat -c %u "$1"; }
gid_of()   { stat -f %g "$1" 2>/dev/null || stat -c %g "$1"; }

build() {
  log "building gosync..."
  (cd "$GOSYNC_DIR" && go build -o "$BIN" ./cmd/rsync) || { echo "BUILD FAILED"; exit 1; }
}

# SSH 连接复用 + 抖动重试。
# 本脚本会发起数百次短连接；sshd 的 MaxStartups 在未认证连接排队时会随机丢弃
# （默认 10:30:100，即排队超过 10 个就 30% 概率被丢），表现为随机的
# "Connection closed by <host> port <port>"，与被测代码无关。
# 用 ControlMaster 复用一条长连接，并对该特定错误做有限重试，保证测试结果只反映
# gosync 自身行为。
SSH_OPTS=(-p "$PORT" -o ConnectTimeout=15 -o ServerAliveInterval=15
          -o ControlMaster=auto -o "ControlPath=/tmp/gosync_e2e_ssh_$$" -o ControlPersist=120)
remote() {
  local out rc attempt
  for attempt in 1 2 3 4 5; do
    out=$(ssh "${SSH_OPTS[@]}" "$RUSER@$HOST" "$@" 2>&1); rc=$?
    if [ "$rc" -eq 255 ] && printf '%s' "$out" | grep -qE 'Connection closed|Connection reset|kex_exchange_identification'; then
      sleep 2; continue
    fi
    printf '%s\n' "$out"
    return "$rc"
  done
  printf '%s\n' "$out"
  return "$rc"
}

ssh_mux_exit() { ssh "${SSH_OPTS[@]}" -O exit "$RUSER@$HOST" >/dev/null 2>&1; }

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
trap 'cleanup_remote; cleanup_local; ssh_mux_exit' EXIT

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

# PUSH-3b: delta 生效断言（--stats Matched > 0）
log "PUSH-3b: delta 生效断言（--stats Matched data > 0）"
head -c 100000 /dev/urandom >> /tmp/gosync_e2e_local_$$/src2/aaa_dir/big.bin
push_stats=$("$BIN" -r --stats /tmp/gosync_e2e_local_$$/src2/ "$RUSER@$HOST:$REMOTE_BASE/push2/" 2>&1)
check_delta "PUSH-3b" "$push_stats"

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
log "PUSH-8: -p/-o/-g 元数据落盘（远端 root chmod/chown 到本地 mode/uid/gid）"
remote "rm -rf $REMOTE_BASE/dst_meta && mkdir -p $REMOTE_BASE/dst_meta"
mkdir -p /tmp/gosync_e2e_local_$$/metasrc
printf 'meta\n' > /tmp/gosync_e2e_local_$$/metasrc/a.txt
chmod 0640 /tmp/gosync_e2e_local_$$/metasrc/a.txt
"$BIN" -r -p -o -g --port="$PORT" /tmp/gosync_e2e_local_$$/metasrc/ "$RUSER@$HOST:$REMOTE_BASE/dst_meta/" >/dev/null 2>&1
p8ec=$?
p8mode="$(remote "stat -c %a $REMOTE_BASE/dst_meta/a.txt" 2>/dev/null)"
p8uid="$(remote "stat -c %u $REMOTE_BASE/dst_meta/a.txt" 2>/dev/null)"
p8gid="$(remote "stat -c %g $REMOTE_BASE/dst_meta/a.txt" 2>/dev/null)"
# 断言对齐源文件的实际 uid/gid（macOS /tmp 为 sticky 目录，新建文件继承 wheel(0)，
# 不能用 id -g 断言；在用户目录下源文件 gid 为 staff(20)）
p8srcuid="$(stat -f %u /tmp/gosync_e2e_local_$$/metasrc/a.txt 2>/dev/null || stat -c %u /tmp/gosync_e2e_local_$$/metasrc/a.txt)"
p8srcgid="$(stat -f %g /tmp/gosync_e2e_local_$$/metasrc/a.txt 2>/dev/null || stat -c %g /tmp/gosync_e2e_local_$$/metasrc/a.txt)"
if [ "$p8ec" = "0" ] && [ "$p8mode" = "640" ] && [ "$p8uid" = "$p8srcuid" ] && [ "$p8gid" = "$p8srcgid" ]; then
  ok "PUSH-8 -p/-o/-g (mode=$p8mode uid=$p8uid gid=$p8gid)"
else
  bad "PUSH-8 -p/-o/-g (exit=$p8ec mode=$p8mode uid=$p8uid gid=$p8gid, want 640/$p8srcuid/$p8srcgid)"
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

# PULL-3b: delta 生效断言（--stats Matched > 0）
log "PULL-3b: delta 生效断言（--stats Matched data > 0）"
remote "head -c 100000 /dev/urandom >> $REMOTE_BASE/dst2/big.bin"
pull_stats=$("$BIN" -r --stats "$RUSER@$HOST:$REMOTE_BASE/dst2/" /tmp/gosync_e2e_local_$$/pull2/ 2>&1)
check_delta "PULL-3b" "$pull_stats"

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
log "PULL-7: -p/-o/-g 元数据落盘（本地 chmod；chown 非 root 为 best-effort 不致命）"
remote "rm -rf $REMOTE_BASE/src_meta && mkdir -p $REMOTE_BASE/src_meta/sub && printf 'm\n' > $REMOTE_BASE/src_meta/a.txt && printf 'n\n' > $REMOTE_BASE/src_meta/sub/b.txt && chmod 0751 $REMOTE_BASE/src_meta/a.txt && chmod 0700 $REMOTE_BASE/src_meta/sub/b.txt && chmod 0750 $REMOTE_BASE/src_meta/sub"
rm -rf /tmp/gosync_e2e_local_$$/pull7
"$BIN" -r -p -o -g --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/src_meta/" /tmp/gosync_e2e_local_$$/pull7/ >/dev/null 2>&1
p7ec=$?
p7m1="$(mode_of /tmp/gosync_e2e_local_$$/pull7/a.txt 2>/dev/null)"
p7m2="$(mode_of /tmp/gosync_e2e_local_$$/pull7/sub/b.txt 2>/dev/null)"
p7m3="$(mode_of /tmp/gosync_e2e_local_$$/pull7/sub 2>/dev/null)"
if [ "$p7ec" = "0" ] && [ "$p7m1" = "751" ] && [ "$p7m2" = "700" ] && [ "$p7m3" = "750" ]; then
  ok "PULL-7 -p/-o/-g (modes=$p7m1/$p7m2/$p7m3)"
else
  bad "PULL-7 -p/-o/-g (exit=$p7ec modes=$p7m1/$p7m2/$p7m3, want 751/700/750)"
fi

# -----------------------------------------------------------------------------
log "PULL-8: --backup 默认 ~ 后缀（覆盖前旧文件备份为 a.txt~）"
remote "rm -rf $REMOTE_BASE/src_bak && mkdir -p $REMOTE_BASE/src_bak && printf 'NEW\n' > $REMOTE_BASE/src_bak/a.txt"
rm -rf /tmp/gosync_e2e_local_$$/pull8
mkdir -p /tmp/gosync_e2e_local_$$/pull8 && printf 'OLD\n' > /tmp/gosync_e2e_local_$$/pull8/a.txt
"$BIN" -r --backup --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/src_bak/" /tmp/gosync_e2e_local_$$/pull8/ >/dev/null 2>&1
p8ec=$?
p8new="$(cat /tmp/gosync_e2e_local_$$/pull8/a.txt 2>/dev/null)"
p8bak="$(cat /tmp/gosync_e2e_local_$$/pull8/a.txt~ 2>/dev/null)"
if [ "$p8ec" = "0" ] && [ "$p8new" = "NEW" ] && [ "$p8bak" = "OLD" ]; then
  ok "PULL-8 --backup ~ suffix (new=$p8new backup=$p8bak)"
else
  bad "PULL-8 --backup ~ suffix (exit=$p8ec new=$p8new backup=$p8bak)"
fi

# -----------------------------------------------------------------------------
log "PULL-9: --backup --backup-dir + --delete（删除项进备份目录、不自我嵌套）"
remote "rm -rf $REMOTE_BASE/src_bak2 && mkdir -p $REMOTE_BASE/src_bak2 && printf 'V3\n' > $REMOTE_BASE/src_bak2/a.txt"
rm -rf /tmp/gosync_e2e_local_$$/pull9
mkdir -p /tmp/gosync_e2e_local_$$/pull9 && printf 'OLD\n' > /tmp/gosync_e2e_local_$$/pull9/a.txt && printf 'KEEP\n' > /tmp/gosync_e2e_local_$$/pull9/extra.txt
"$BIN" -r --backup --backup-dir=backups --delete --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/src_bak2/" /tmp/gosync_e2e_local_$$/pull9/ >/dev/null 2>&1
p9ec=$?
p9new="$(cat /tmp/gosync_e2e_local_$$/pull9/a.txt 2>/dev/null)"
p9a="$(cat /tmp/gosync_e2e_local_$$/pull9/backups/a.txt 2>/dev/null)"
p9e="$(cat /tmp/gosync_e2e_local_$$/pull9/backups/extra.txt 2>/dev/null)"
p9gone=$([ -e /tmp/gosync_e2e_local_$$/pull9/extra.txt ] && echo NO || echo YES)
if [ "$p9ec" = "0" ] && [ "$p9new" = "V3" ] && [ "$p9a" = "OLD" ] && [ "$p9e" = "KEEP" ] && [ "$p9gone" = "YES" ]; then
  ok "PULL-9 --backup-dir + --delete (backup-a=$p9a backup-extra=$p9e)"
else
  bad "PULL-9 --backup-dir + --delete (exit=$p9ec new=$p9new a=$p9a extra=$p9e gone=$p9gone)"
fi

# -----------------------------------------------------------------------------
log "PUSH-9: --backup 默认 ~ 后缀（远端 C receiver 执行备份）"
remote "rm -rf $REMOTE_BASE/dst_bak && mkdir -p $REMOTE_BASE/dst_bak && printf 'REMOTE-OLD\n' > $REMOTE_BASE/dst_bak/a.txt"
rm -rf /tmp/gosync_e2e_local_$$/push9
mkdir -p /tmp/gosync_e2e_local_$$/push9 && printf 'LOCAL-NEW\n' > /tmp/gosync_e2e_local_$$/push9/a.txt
"$BIN" -r --backup --port="$PORT" /tmp/gosync_e2e_local_$$/push9/ "$RUSER@$HOST:$REMOTE_BASE/dst_bak/" >/dev/null 2>&1
q9ec=$?
q9new="$(remote cat $REMOTE_BASE/dst_bak/a.txt 2>/dev/null)"
q9bak="$(remote cat $REMOTE_BASE/dst_bak/a.txt~ 2>/dev/null)"
if [ "$q9ec" = "0" ] && [ "$q9new" = "LOCAL-NEW" ] && [ "$q9bak" = "REMOTE-OLD" ]; then
  ok "PUSH-9 --backup ~ suffix (new=$q9new backup=$q9bak)"
else
  bad "PUSH-9 --backup ~ suffix (exit=$q9ec new=$q9new backup=$q9bak)"
fi

# -----------------------------------------------------------------------------
log "PULL-10: 符号链接 pull — -r 跳过 / -a 落盘（file list 解析错位死锁回归）"
remote "rm -rf $REMOTE_BASE/src_sl && mkdir -p $REMOTE_BASE/src_sl/sub && ln -sf /etc/hostname $REMOTE_BASE/src_sl/link && printf 'n\n' > $REMOTE_BASE/src_sl/a.txt && ln -sf ../a.txt $REMOTE_BASE/src_sl/sub/rel"
rm -rf /tmp/gosync_e2e_local_$$/pull10r /tmp/gosync_e2e_local_$$/pull10a
"$BIN" -r --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/src_sl/" /tmp/gosync_e2e_local_$$/pull10r/ >/dev/null 2>&1
t0ec=$?
t0txt="$(cat /tmp/gosync_e2e_local_$$/pull10r/a.txt 2>/dev/null)"
t0nolink=$([ -e /tmp/gosync_e2e_local_$$/pull10r/link ] && echo NO || echo YES)
"$BIN" -ra --port="$PORT" "$RUSER@$HOST:$REMOTE_BASE/src_sl/" /tmp/gosync_e2e_local_$$/pull10a/ >/dev/null 2>&1
t1ec=$?
t1link="$(readlink /tmp/gosync_e2e_local_$$/pull10a/link 2>/dev/null)"
t1rel="$(readlink /tmp/gosync_e2e_local_$$/pull10a/sub/rel 2>/dev/null)"
if [ "$t0ec" = "0" ] && [ "$t0txt" = "n" ] && [ "$t0nolink" = "YES" ] && [ "$t1ec" = "0" ] && [ "$t1link" = "/etc/hostname" ] && [ "$t1rel" = "../a.txt" ]; then
  ok "PULL-10 symlink pull (-r skip / -a target ok)"
else
  bad "PULL-10 symlink pull (-r exit=$t0ec txt=$t0txt nolink=$t0nolink; -a exit=$t1ec link=$t1link rel=$t1rel)"
fi

# -----------------------------------------------------------------------------
log "DRYRUN-1: --dry-run 不产生传输"
remote "rm -rf $REMOTE_BASE/dst3 && mkdir -p $REMOTE_BASE/dst3"
"$BIN" -r -n /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/dst3/" >/dev/null 2>&1
n="$(remote "find $REMOTE_BASE/dst3 -type f | wc -l")"
if [ "$n" = "0" ]; then ok "DRYRUN-1 远端为空"; else bad "DRYRUN-1 远端出现 $n 个文件"; fi

# -----------------------------------------------------------------------------
# v0.6: negotiated checksum / compression algorithms
# -----------------------------------------------------------------------------
log "ALGO-1: 显式 --checksum-choice push (xxh128 / xxh3 / md5)"
for csum in xxh128 xxh3 md5; do
  remote "rm -rf $REMOTE_BASE/algo_csum_$csum && mkdir -p $REMOTE_BASE/algo_csum_$csum"
  "$BIN" -r --checksum-choice=$csum /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/algo_csum_$csum/" >/dev/null 2>&1 \
    && check_md5 "ALGO-1 checksum-choice=$csum" /tmp/gosync_e2e_local_$$/src "$REMOTE_BASE/algo_csum_$csum" \
    || bad "ALGO-1 checksum-choice=$csum (gorsync 退出失败)"
done

log "ALGO-2: 显式 --compress-choice push (zstd / lz4 / zlib)"
for codec in zstd lz4 zlib; do
  remote "rm -rf $REMOTE_BASE/algo_comp_$codec && mkdir -p $REMOTE_BASE/algo_comp_$codec"
  "$BIN" -r -z --compress-choice=$codec /tmp/gosync_e2e_local_$$/src/ "$RUSER@$HOST:$REMOTE_BASE/algo_comp_$codec/" >/dev/null 2>&1 \
    && check_md5 "ALGO-2 compress-choice=$codec" /tmp/gosync_e2e_local_$$/src "$REMOTE_BASE/algo_comp_$codec" \
    || bad "ALGO-2 compress-choice=$codec (gorsync 退出失败)"
done

log "ALGO-3: 压缩 delta 生效（默认协商 + --stats Matched data > 0）"
# src2 已含 50MB big.bin；追加后走默认协商（xxh128 + zstd）的 delta push
head -c 100000 /dev/urandom >> /tmp/gosync_e2e_local_$$/src2/aaa_dir/big.bin
algo3_stats=$("$BIN" -r -z --stats /tmp/gosync_e2e_local_$$/src2/ "$RUSER@$HOST:$REMOTE_BASE/push2/" 2>&1)
check_delta "ALGO-3 compressed delta" "$algo3_stats"

# =============================================================================
# v0.7: 完整过滤规则引擎（filter syntax，socket 传输 + 本地过滤 + delete 保护）
# -----------------------------------------------------------------------------
log "FL-1: push --exclude"
flsrc=/tmp/gosync_e2e_local_$$/flsrc
rm -rf "$flsrc"; mkdir -p "$flsrc/sub"
printf 'keep me\n'     > "$flsrc/keep.txt"
printf 'log data\n'    > "$flsrc/a.log"
printf 'log sub\n'     > "$flsrc/sub/b.log"
printf 'sub content\n' > "$flsrc/sub/c.txt"
remote "rm -rf $REMOTE_BASE/fl1 && mkdir -p $REMOTE_BASE/fl1"
"$BIN" -r --exclude='*.log' "$flsrc/" "$RUSER@$HOST:$REMOTE_BASE/fl1/" >/dev/null 2>&1 \
  || bad "FL-1 (gorsync 退出失败)"
remote "test -f $REMOTE_BASE/fl1/keep.txt && test -f $REMOTE_BASE/fl1/sub/c.txt && test ! -e $REMOTE_BASE/fl1/a.log && test ! -e $REMOTE_BASE/fl1/sub/b.log" \
  && ok "FL-1 push --exclude (keep.txt/c.txt 在, a.log/b.log 排除)" || bad "FL-1 远端文件集不符"

# -----------------------------------------------------------------------------
log "FL-2: push --filter 保序组合（include 必须先于 exclude 命中）"
remote "rm -rf $REMOTE_BASE/fl2 && mkdir -p $REMOTE_BASE/fl2"
"$BIN" -r --filter='- *.log' --filter='+ sub/' --filter='- /*' "$flsrc/" "$RUSER@$HOST:$REMOTE_BASE/fl2/" >/dev/null 2>&1 \
  || bad "FL-2 (gorsync 退出失败)"
remote "test -f $REMOTE_BASE/fl2/sub/c.txt && test ! -e $REMOTE_BASE/fl2/sub/b.log && test ! -e $REMOTE_BASE/fl2/keep.txt && test ! -e $REMOTE_BASE/fl2/a.log" \
  && ok "FL-2 --filter 保序（- *.log 首中排除 b.log，- /* 排除顶层其余）" || bad "FL-2 远端文件集不符"

# -----------------------------------------------------------------------------
log "FL-3: pull --exclude（socket 规则路径）"
remote "rm -rf $REMOTE_BASE/fl3"
"$BIN" -r "$flsrc/" "$RUSER@$HOST:$REMOTE_BASE/fl3/" >/dev/null 2>&1 \
  || bad "FL-3 预备 push 失败"
rm -rf /tmp/gosync_e2e_local_$$/fl3_out
"$BIN" -r --exclude='*.log' "$RUSER@$HOST:$REMOTE_BASE/fl3/" /tmp/gosync_e2e_local_$$/fl3_out/ >/dev/null 2>&1 \
  || bad "FL-3 (gorsync 退出失败)"
[ -f /tmp/gosync_e2e_local_$$/fl3_out/keep.txt ] && [ -f /tmp/gosync_e2e_local_$$/fl3_out/sub/c.txt ] \
  && [ ! -e /tmp/gosync_e2e_local_$$/fl3_out/a.log ] && [ ! -e /tmp/gosync_e2e_local_$$/fl3_out/sub/b.log ] \
  && ok "FL-3 pull --exclude（本地 a.log/b.log 未落地）" || bad "FL-3 本地文件集不符"

# -----------------------------------------------------------------------------
log "FL-4: push --delete --exclude（排除项在远端受保护不被删）"
# 远端先放一个将被排除的杂项文件；本地无此文件；--delete --exclude 应保留它
remote "echo stray > $REMOTE_BASE/fl1/stray.log"
"$BIN" -r --delete --exclude='*.log' "$flsrc/" "$RUSER@$HOST:$REMOTE_BASE/fl1/" >/dev/null 2>&1 \
  || bad "FL-4 (gorsync 退出失败)"
remote "test -f $REMOTE_BASE/fl1/stray.log" \
  && ok "FL-4 --delete --exclude (stray.log 受保护)" || bad "FL-4 stray.log 被误删"

# -----------------------------------------------------------------------------
log "FL-5: push --delete-excluded（排除项一并删除）"
"$BIN" -r --delete --delete-excluded --exclude='*.log' "$flsrc/" "$RUSER@$HOST:$REMOTE_BASE/fl1/" >/dev/null 2>&1 \
  || bad "FL-5 (gorsync 退出失败)"
remote "test ! -e $REMOTE_BASE/fl1/stray.log && test ! -e $REMOTE_BASE/fl1/a.log && test -f $REMOTE_BASE/fl1/keep.txt" \
  && ok "FL-5 --delete-excluded (stray.log/a.log 已删, keep.txt 保留)" || bad "FL-5 远端状态不符"

# -----------------------------------------------------------------------------
log "FL-6: pull --delete --exclude（本地排除项受保护不被删）"
# 本地先造一个排除名文件；远端没有；pull --delete --exclude 应保留它
mkdir -p /tmp/gosync_e2e_local_$$/fl3_out
echo local-extra > /tmp/gosync_e2e_local_$$/fl3_out/local_extra.log
"$BIN" -r --delete --exclude='*.log' "$RUSER@$HOST:$REMOTE_BASE/fl3/" /tmp/gosync_e2e_local_$$/fl3_out/ >/dev/null 2>&1 \
  || bad "FL-6 (gorsync 退出失败)"
[ -f /tmp/gosync_e2e_local_$$/fl3_out/local_extra.log ] \
  && ok "FL-6 pull --delete --exclude (local_extra.log 受保护)" || bad "FL-6 local_extra.log 被误删"

# =============================================================================
# v0.7: 硬链接（-H，proto>=30 XMIT_HLINKED/HLINK_FIRST 缩写条目）
# -----------------------------------------------------------------------------
remote_inode_group() { # $1=远端文件1 $2=文件2 $3=文件3 → 三者同 inode 且 nlink>=3 时输出 inode
  remote "stat -c '%i %h' $1 $2 $3" | awk 'NR==1{i=$1;n=$2;next} $1!=i{exit} $2>n{n=$2} END{if(n>=3)print i}'
}

log "HL-1: push -H 首同步（硬链接组远端归组）"
hlsrc=/tmp/gosync_e2e_local_$$/hlsrc
rm -rf "$hlsrc"; mkdir -p "$hlsrc"
printf 'hard linked payload\n' > "$hlsrc/a.txt"
printf 'plain file\n'          > "$hlsrc/b.txt"
ln "$hlsrc/a.txt" "$hlsrc/c.txt"
ln "$hlsrc/a.txt" "$hlsrc/d.txt"
remote "rm -rf $REMOTE_BASE/hl1 && mkdir -p $REMOTE_BASE/hl1"
"$BIN" -a -H "$hlsrc/" "$RUSER@$HOST:$REMOTE_BASE/hl1/" >/dev/null 2>&1 \
  || bad "HL-1 (gorsync 退出失败)"
hl_inode="$(remote_inode_group $REMOTE_BASE/hl1/a.txt $REMOTE_BASE/hl1/c.txt $REMOTE_BASE/hl1/d.txt)"
if [ -n "$hl_inode" ]; then
  ok "HL-1 push -H (a/c/d 同 inode=$hl_inode, nlink>=3)"
else
  bad "HL-1 远端硬链接组未归组"
fi
remote "md5sum $REMOTE_BASE/hl1/a.txt $REMOTE_BASE/hl1/c.txt $REMOTE_BASE/hl1/d.txt | awk '{print \$1}' | sort -u | wc -l | grep -q '^1$'" \
  && ok "HL-1 三个文件内容一致" || bad "HL-1 内容不一致"

# -----------------------------------------------------------------------------
log "HL-2: push -H 增量更新（整组重链到新 inode，对齐官方 3.2.7 行为）"
printf 'hard linked payload v2\n' > "$hlsrc/a.txt"
"$BIN" -a -H "$hlsrc/" "$RUSER@$HOST:$REMOTE_BASE/hl1/" >/dev/null 2>&1 \
  || bad "HL-2 (gorsync 退出失败)"
hl_inode2="$(remote_inode_group $REMOTE_BASE/hl1/a.txt $REMOTE_BASE/hl1/c.txt $REMOTE_BASE/hl1/d.txt)"
if [ -n "$hl_inode2" ]; then
  ok "HL-2 push -H 更新后整组重链 (inode=$hl_inode2)"
else
  bad "HL-2 更新后硬链接组未归组"
fi
remote "grep -q 'v2' $REMOTE_BASE/hl1/d.txt" \
  && ok "HL-2 follower 内容跟随更新" || bad "HL-2 follower 内容未更新"

# -----------------------------------------------------------------------------
log "HL-3: pull -H（本地落地为硬链接）"
rm -rf /tmp/gosync_e2e_local_$$/hl_out
"$BIN" -a -H "$RUSER@$HOST:$REMOTE_BASE/hl1/" /tmp/gosync_e2e_local_$$/hl_out/ >/dev/null 2>&1 \
  || bad "HL-3 (gorsync 退出失败)"
hl_local_inodes="$(stat -f '%i' /tmp/gosync_e2e_local_$$/hl_out/a.txt /tmp/gosync_e2e_local_$$/hl_out/c.txt /tmp/gosync_e2e_local_$$/hl_out/d.txt 2>/dev/null | sort -u | wc -l | tr -d ' ')"
hl_local_nlink="$(stat -f '%l' /tmp/gosync_e2e_local_$$/hl_out/a.txt 2>/dev/null)"
if [ "$hl_local_inodes" = "1" ] && [ "$hl_local_nlink" -ge 3 ] 2>/dev/null; then
  ok "HL-3 pull -H (本地同 inode, nlink=$hl_local_nlink)"
else
  bad "HL-3 本地硬链接未落地 (distinct_inodes=$hl_local_inodes nlink=$hl_local_nlink)"
fi

# -----------------------------------------------------------------------------
log "HL-4: pull -H 增量（leader 重传后 follower 重新归组）"
remote "echo 'hard linked payload v3' > $REMOTE_BASE/hl1/a.txt"
"$BIN" -a -H "$RUSER@$HOST:$REMOTE_BASE/hl1/" /tmp/gosync_e2e_local_$$/hl_out/ >/dev/null 2>&1 \
  || bad "HL-4 (gorsync 退出失败)"
hl_local_inodes2="$(stat -f '%i' /tmp/gosync_e2e_local_$$/hl_out/a.txt /tmp/gosync_e2e_local_$$/hl_out/c.txt /tmp/gosync_e2e_local_$$/hl_out/d.txt 2>/dev/null | sort -u | wc -l | tr -d ' ')"
hl_local_nlink2="$(stat -f '%l' /tmp/gosync_e2e_local_$$/hl_out/a.txt 2>/dev/null)"
if [ "$hl_local_inodes2" = "1" ] && [ "$hl_local_nlink2" -ge 3 ] 2>/dev/null; then
  ok "HL-4 pull -H 增量重链 (nlink=$hl_local_nlink2)"
else
  bad "HL-4 增量后硬链接未归组 (distinct_inodes=$hl_local_inodes2 nlink=$hl_local_nlink2)"
fi
grep -q 'v3' /tmp/gosync_e2e_local_$$/hl_out/d.txt \
  && ok "HL-4 follower 内容跟随更新" || bad "HL-4 follower 内容未更新"

# =============================================================================
# v0.8: 设备/特殊文件 (-D)、扩展属性 (-X)、ACL (-A)
# =============================================================================

# xattr 名字的本地形态：darwin 无命名空间前缀（wire 的 user.tag 落地为 tag），
# Linux 本地名与 wire 名一致（user.tag）。
if [ "$(uname)" = "Darwin" ]; then
  XA_LOCAL_TAG=tag
  XA_LOCAL_SMALL=small       # wire user.small → 本地 small
  XA_LOCAL_BIG=big           # wire user.big → 本地 big
  XA_SET_NAME=color          # 本地设 color → wire user.color
else
  XA_LOCAL_TAG=user.tag
  XA_LOCAL_SMALL=user.small
  XA_LOCAL_BIG=user.big
  XA_SET_NAME=user.color     # 本地设 user.color → wire user.color
fi

log "D-1: pull -D（远端 fifo → 本地落地）"
remote "rm -rf $REMOTE_BASE/d1 && mkdir -p $REMOTE_BASE/d1/src && printf 'regular' > $REMOTE_BASE/d1/src/a.txt && mkfifo $REMOTE_BASE/d1/src/pipe"
# 源目录带尾斜杠 → 直接铺进目标目录（d1/pipe），避免多一层 src/
rm -rf /tmp/gosync_e2e_local_$$/d1 && mkdir -p /tmp/gosync_e2e_local_$$/d1
"$BIN" -a -D "$RUSER@$HOST:$REMOTE_BASE/d1/src/" /tmp/gosync_e2e_local_$$/d1/ >/dev/null 2>&1 \
  && ok "D-1 pull -D（fifo 条目解析无死锁）" || bad "D-1 pull -D 退出失败"
[ -p /tmp/gosync_e2e_local_$$/d1/pipe ] \
  && ok "D-1 pull -D fifo 本地落地" || bad "D-1 fifo 未落地"
[ "$(cat /tmp/gosync_e2e_local_$$/d1/a.txt 2>/dev/null)" = "regular" ] \
  && ok "D-1 pull -D 同批普通文件正常" || bad "D-1 普通文件内容不符"

log "D-2: push -D（本地 fifo → 远端）"
rm -rf /tmp/gosync_e2e_local_$$/d2src && mkdir -p /tmp/gosync_e2e_local_$$/d2src
printf 'regular' > /tmp/gosync_e2e_local_$$/d2src/a.txt
mkfifo /tmp/gosync_e2e_local_$$/d2src/pipe
remote "rm -rf $REMOTE_BASE/d2 && mkdir -p $REMOTE_BASE/d2"
"$BIN" -a -D /tmp/gosync_e2e_local_$$/d2src/ "$RUSER@$HOST:$REMOTE_BASE/d2/" >/dev/null 2>&1 \
  && ok "D-2 push -D（fifo wire 编码）" || bad "D-2 push -D 退出失败"
remote "test -p $REMOTE_BASE/d2/pipe" \
  && ok "D-2 push -D fifo 远端落地" || bad "D-2 远端 fifo 未落地"
remote "test -f $REMOTE_BASE/d2/a.txt" \
  && ok "D-2 push -D 同批普通文件落地" || bad "D-2 普通文件未落地"

log "X-1: pull -X（扩展属性 wire 解析 + 落地）"
remote "rm -rf $REMOTE_BASE/x1 && mkdir -p $REMOTE_BASE/x1 && printf 'xattr' > $REMOTE_BASE/x1/f.txt && python3 -c 'import os;os.setxattr(\"$REMOTE_BASE/x1/f.txt\",\"user.tag\",b\"remote\")'"
rm -rf /tmp/gosync_e2e_local_$$/x1 && mkdir -p /tmp/gosync_e2e_local_$$/x1
"$BIN" -a -X "$RUSER@$HOST:$REMOTE_BASE/x1/" /tmp/gosync_e2e_local_$$/x1/ >/dev/null 2>&1 \
  && ok "X-1 pull -X（xattr wire 解析无死锁）" || bad "X-1 pull -X 退出失败"
xattr -p "$XA_LOCAL_TAG" /tmp/gosync_e2e_local_$$/x1/f.txt 2>/dev/null | grep -q remote \
  && ok "X-1 pull -X 本地 xattr 落地 ($XA_LOCAL_TAG=remote)" || bad "X-1 xattr $XA_LOCAL_TAG 未落地"

log "X-2: push -X（本地 xattr → 远端）"
rm -rf /tmp/gosync_e2e_local_$$/x2src && mkdir -p /tmp/gosync_e2e_local_$$/x2src
printf 'xattr push' > /tmp/gosync_e2e_local_$$/x2src/f.txt
xattr -w "$XA_SET_NAME" blue /tmp/gosync_e2e_local_$$/x2src/f.txt 2>/dev/null || true
remote "rm -rf $REMOTE_BASE/x2 && mkdir -p $REMOTE_BASE/x2"
"$BIN" -a -X /tmp/gosync_e2e_local_$$/x2src/ "$RUSER@$HOST:$REMOTE_BASE/x2/" >/dev/null 2>&1 \
  && ok "X-2 push -X（xattr wire 编码）" || bad "X-2 push -X 退出失败"
remote "python3 -c 'import os;assert os.getxattr(\"$REMOTE_BASE/x2/f.txt\",\"user.color\")==b\"blue\"'" \
  && ok "X-2 push -X 远端 xattr 落地" || bad "X-2 远端 user.color 不符"

# 超长值（>MAX_FULL_DATUM=32）在线上只发 16 字节 MD5 摘要，接收端通过
# send_xattr_request 二次请求索取完整值并落地（xattrs.c abbrev 往返）。
# 关键：既要把完整值拿回来，又不能让请求/响应字节把后续流带偏。
log "X-3: pull -X 超长值（摘要 + 二次请求完整落地）"
remote "rm -rf $REMOTE_BASE/x3 && mkdir -p $REMOTE_BASE/x3 && printf 'big xattr\n' > $REMOTE_BASE/x3/a.txt && printf 'plain\n' > $REMOTE_BASE/x3/b.txt && python3 -c '
import os
os.setxattr(\"$REMOTE_BASE/x3/a.txt\",\"user.big\",b\"B\"*40)
os.setxattr(\"$REMOTE_BASE/x3/a.txt\",\"user.small\",b\"ok\")
'"
rm -rf /tmp/gosync_e2e_local_$$/x3 && mkdir -p /tmp/gosync_e2e_local_$$/x3
"$BIN" -a -X "$RUSER@$HOST:$REMOTE_BASE/x3/" /tmp/gosync_e2e_local_$$/x3/ >/dev/null 2>&1 \
  && ok "X-3 pull -X 超长值（无流错位）" || bad "X-3 pull -X 超长值退出失败"
[ "$(cat /tmp/gosync_e2e_local_$$/x3/a.txt 2>/dev/null)" = "big xattr" ] \
  && [ "$(cat /tmp/gosync_e2e_local_$$/x3/b.txt 2>/dev/null)" = "plain" ] \
  && ok "X-3 后续条目/文件未受影响" || bad "X-3 文件内容受损（流错位）"
[ "$(xattr -p "$XA_LOCAL_BIG" /tmp/gosync_e2e_local_$$/x3/a.txt 2>/dev/null)" = "$(python3 -c 'print("B"*40)')" ] \
  && ok "X-3 超长值完整落地（40 字节）" || bad "X-3 超长值未完整落地"
xattr -p "$XA_LOCAL_SMALL" /tmp/gosync_e2e_local_$$/x3/a.txt 2>/dev/null | grep -q ok \
  && ok "X-3 同条目的小值仍然落地" || bad "X-3 同条目小值未落地"

log "X-4: push -X 超长值（sender 响应二次请求完整落地）"
rm -rf /tmp/gosync_e2e_local_$$/x4src && mkdir -p /tmp/gosync_e2e_local_$$/x4src
printf 'big push\n' > /tmp/gosync_e2e_local_$$/x4src/a.txt
printf 'plain\n' > /tmp/gosync_e2e_local_$$/x4src/b.txt
xattr -w "$XA_SET_NAME" blue /tmp/gosync_e2e_local_$$/x4src/a.txt 2>/dev/null || true
xattr -w big "$(python3 -c 'print("B"*40)')" /tmp/gosync_e2e_local_$$/x4src/a.txt 2>/dev/null || true
remote "rm -rf $REMOTE_BASE/x4 && mkdir -p $REMOTE_BASE/x4"
"$BIN" -a -X /tmp/gosync_e2e_local_$$/x4src/ "$RUSER@$HOST:$REMOTE_BASE/x4/" >/dev/null 2>&1 \
  && ok "X-4 push -X 含超长值仍成功" || bad "X-4 push -X 退出失败"
remote "python3 -c 'import os;assert os.getxattr(\"$REMOTE_BASE/x4/a.txt\",\"user.color\")==b\"blue\"'" \
  && ok "X-4 超长值旁的小值仍落地" || bad "X-4 小值未落地"
remote "python3 -c 'import os;assert os.getxattr(\"$REMOTE_BASE/x4/a.txt\",\"user.big\")==b\"B\"*40'" \
  && ok "X-4 超长值完整落地（40 字节）" || bad "X-4 超长值未完整落地"
remote "test -f $REMOTE_BASE/x4/b.txt" \
  && ok "X-4 同批其他文件正常" || bad "X-4 其他文件缺失"

# 远端 ACL 文本（libacl acl_to_text；远端没有 getfacl 命令，直接调库）
remote_acl_text() { # $1=远端文件
  remote "python3 -c '
import ctypes
l=ctypes.CDLL(\"libacl.so.1\")
l.acl_get_file.restype=ctypes.c_void_p
l.acl_get_file.argtypes=[ctypes.c_char_p,ctypes.c_int]
l.acl_to_text.restype=ctypes.c_char_p
l.acl_to_text.argtypes=[ctypes.c_void_p,ctypes.c_void_p]
a=l.acl_get_file(b\"$1\",0x8000)
print(l.acl_to_text(a,None).decode().strip() if a else \"\")
'"
}

log "A-1: pull -A（ACL wire 解析 + 本地落地）"
remote "rm -rf $REMOTE_BASE/a1 && mkdir -p $REMOTE_BASE/a1 && printf 'acl' > $REMOTE_BASE/a1/f.txt && python3 -c 'import ctypes;l=ctypes.CDLL(\"libacl.so.1\");l.acl_from_text.restype=ctypes.c_void_p;l.acl_from_text.argtypes=[ctypes.c_char_p];l.acl_set_file.argtypes=[ctypes.c_char_p,ctypes.c_int,ctypes.c_void_p];a=l.acl_from_text(b\"u::rwx,g::r-x,m::rwx,o::r-x,u:0:rw-\");l.acl_set_file(b\"$REMOTE_BASE/a1/f.txt\",0x8000,a)'"
rm -rf /tmp/gosync_e2e_local_$$/a1 && mkdir -p /tmp/gosync_e2e_local_$$/a1
"$BIN" -a -A "$RUSER@$HOST:$REMOTE_BASE/a1/" /tmp/gosync_e2e_local_$$/a1/ >/dev/null 2>&1 \
  && ok "A-1 pull -A（ACL wire 解析无死锁）" || bad "A-1 pull -A 退出失败"
[ "$(cat /tmp/gosync_e2e_local_$$/a1/f.txt 2>/dev/null)" = "acl" ] \
  && ok "A-1 pull -A 文件内容正确" || bad "A-1 文件内容不符"
if [ "$(uname)" = "Darwin" ]; then
  # macOS 扩展 ACL：named ACE 落地为 "user:xxx allow"
  ls -le /tmp/gosync_e2e_local_$$/a1/f.txt 2>/dev/null | grep -q "allow" \
    && ok "A-1 pull -A 本地扩展 ACL 落地" || bad "A-1 本地 ACL 未落地"
fi

log "A-2: push -A（本地 ACL → 远端 POSIX ACL）"
if [ "$(uname)" = "Darwin" ]; then
  rm -rf /tmp/gosync_e2e_local_$$/a2src && mkdir -p /tmp/gosync_e2e_local_$$/a2src
  printf 'acl push' > /tmp/gosync_e2e_local_$$/a2src/f.txt
  /bin/chmod 664 /tmp/gosync_e2e_local_$$/a2src/f.txt
  /bin/chmod +a "user:$(whoami) allow read,write" /tmp/gosync_e2e_local_$$/a2src/f.txt 2>/dev/null
  /bin/chmod +a "group:$(id -gn) allow read" /tmp/gosync_e2e_local_$$/a2src/f.txt 2>/dev/null
  remote "rm -rf $REMOTE_BASE/a2 && mkdir -p $REMOTE_BASE/a2"
  "$BIN" -a -A /tmp/gosync_e2e_local_$$/a2src/ "$RUSER@$HOST:$REMOTE_BASE/a2/" >/dev/null 2>&1 \
    && ok "A-2 push -A（ACL wire 编码）" || bad "A-2 push -A 退出失败"
  acl_text="$(remote_acl_text "$REMOTE_BASE/a2/f.txt")"
  # 关键断言 1：本地 user ACE 必须编码成 user 条目（曾是 group 条目的 bug 点）
  printf '%s\n' "$acl_text" | grep -q "^user:[0-9]*:rw-" \
    && ok "A-2 远端 landing 为 user 条目（$(printf '%s' "$acl_text" | grep '^user:[0-9]' | head -1)）" \
    || bad "A-2 远端 user 条目缺失/被错编成 group（实际: $(printf '%s' "$acl_text" | tr '\n' ' ')）"
  printf '%s\n' "$acl_text" | grep -q "^group:[^:]*:r--" \
    && ok "A-2 远端 group 条目落地" || bad "A-2 远端 group 条目缺失"
else
  ok "A-2 skipped（本地非 macOS，构造 POSIX ACL 需 setfacl）"
fi

# -----------------------------------------------------------------------------
# --bwlimit 带宽限速（v0.9）
# -----------------------------------------------------------------------------
log "BW-1: push --bwlimit（选项被接受 + 内容正确）"
remote "rm -rf $REMOTE_BASE/bw1 && mkdir -p $REMOTE_BASE/bw1"
rm -rf /tmp/gosync_e2e_local_$$/bw1src && mkdir -p /tmp/gosync_e2e_local_$$/bw1src
printf 'bwlimit push payload' > /tmp/gosync_e2e_local_$$/bw1src/f.txt
"$BIN" -a --bwlimit=512 /tmp/gosync_e2e_local_$$/bw1src/ "$RUSER@$HOST:$REMOTE_BASE/bw1/" >/dev/null 2>&1 \
  && ok "BW-1 push --bwlimit=512 退出成功" || bad "BW-1 push --bwlimit 退出失败"
[ "$(remote "cat $REMOTE_BASE/bw1/f.txt")" = "bwlimit push payload" ] \
  && ok "BW-1 内容正确" || bad "BW-1 内容不符"

log "BW-2: pull --bwlimit（选项被接受 + 内容正确）"
rm -rf /tmp/gosync_e2e_local_$$/bw2 && mkdir -p /tmp/gosync_e2e_local_$$/bw2
"$BIN" -a --bwlimit=512 "$RUSER@$HOST:$REMOTE_BASE/bw1/" /tmp/gosync_e2e_local_$$/bw2/ >/dev/null 2>&1 \
  && ok "BW-2 pull --bwlimit=512 退出成功" || bad "BW-2 pull --bwlimit 退出失败"
[ "$(cat /tmp/gosync_e2e_local_$$/bw2/f.txt)" = "bwlimit push payload" ] \
  && ok "BW-2 内容正确" || bad "BW-2 内容不符"

log "BW-3: push --bwlimit=128（限速生效：1MB 文件理论 8s，断言耗时 >= 5s）"
remote "rm -rf $REMOTE_BASE/bw3 && mkdir -p $REMOTE_BASE/bw3"
rm -rf /tmp/gosync_e2e_local_$$/bw3src && mkdir -p /tmp/gosync_e2e_local_$$/bw3src
head -c 1048576 /dev/urandom > /tmp/gosync_e2e_local_$$/bw3src/big.bin
t0=$(date +%s)
"$BIN" -a --bwlimit=128 /tmp/gosync_e2e_local_$$/bw3src/ "$RUSER@$HOST:$REMOTE_BASE/bw3/" >/dev/null 2>&1
t1=$(date +%s)
el=$((t1 - t0))
if [ "$el" -ge 5 ]; then
  ok "BW-3 限速生效（1MB@128KB/s 耗时 ${el}s >= 5s）"
else
  bad "BW-3 限速未生效（1MB 耗时 ${el}s < 5s，疑似不限速直传）"
fi
[ "$(remote "md5sum $REMOTE_BASE/bw3/big.bin | awk '{print \$1}'")" = "$(md5_of /tmp/gosync_e2e_local_$$/bw3src/big.bin)" ] \
  && ok "BW-3 内容正确" || bad "BW-3 内容不符"

# -----------------------------------------------------------------------------
# --inplace / --append / --append-verify（v0.9）
# -----------------------------------------------------------------------------
inode_of() { stat -f %i "$1" 2>/dev/null || stat -c %i "$1"; }
literal_of() { # 从 --stats 输出提取 Literal data 字节数
  printf '%s\n' "$1" | sed -n 's/^Literal data: \([0-9,]*\) bytes.*/\1/p' | tr -d ','
}

log "IP-1: pull --inplace（增量更新后 inode 保持 + 内容正确）"
remote "rm -rf $REMOTE_BASE/ip1 && mkdir -p $REMOTE_BASE/ip1 && head -c 524288 /dev/urandom > $REMOTE_BASE/ip1/big.bin"
rm -rf /tmp/gosync_e2e_local_$$/ip1 && mkdir -p /tmp/gosync_e2e_local_$$/ip1
"$BIN" -a "$RUSER@$HOST:$REMOTE_BASE/ip1/" /tmp/gosync_e2e_local_$$/ip1/ >/dev/null 2>&1 \
  && ok "IP-1 首次 pull 完成" || bad "IP-1 首次 pull 失败"
ino0=$(inode_of /tmp/gosync_e2e_local_$$/ip1/big.bin)
remote "head -c 64 /dev/urandom | dd of=$REMOTE_BASE/ip1/big.bin bs=1 seek=100000 conv=notrunc 2>/dev/null"
"$BIN" -a --inplace "$RUSER@$HOST:$REMOTE_BASE/ip1/" /tmp/gosync_e2e_local_$$/ip1/ >/dev/null 2>&1 \
  && ok "IP-1 pull --inplace 退出成功" || bad "IP-1 pull --inplace 退出失败"
ino1=$(inode_of /tmp/gosync_e2e_local_$$/ip1/big.bin)
[ -n "$ino0" ] && [ "$ino0" = "$ino1" ] \
  && ok "IP-1 inode 保持（${ino0}）" || bad "IP-1 inode 变化（${ino0} -> ${ino1}，inplace 未生效）"
rmd5=$(remote "md5sum $REMOTE_BASE/ip1/big.bin | awk '{print \$1}'")
[ "$rmd5" = "$(md5_of /tmp/gosync_e2e_local_$$/ip1/big.bin)" ] \
  && ok "IP-1 内容正确" || bad "IP-1 内容不符"

log "AP-1: pull --append（只传尾部字面数据）"
remote "rm -rf $REMOTE_BASE/ap1 && mkdir -p $REMOTE_BASE/ap1 && head -c 524288 /dev/urandom > $REMOTE_BASE/ap1/f.bin"
rm -rf /tmp/gosync_e2e_local_$$/ap1 && mkdir -p /tmp/gosync_e2e_local_$$/ap1
"$BIN" -a "$RUSER@$HOST:$REMOTE_BASE/ap1/" /tmp/gosync_e2e_local_$$/ap1/ >/dev/null 2>&1 \
  && ok "AP-1 首次 pull 完成" || bad "AP-1 首次 pull 失败"
head -c 262144 /tmp/gosync_e2e_local_$$/ap1/f.bin > /tmp/gosync_e2e_local_$$/ap1/f.tmp && mv /tmp/gosync_e2e_local_$$/ap1/f.tmp /tmp/gosync_e2e_local_$$/ap1/f.bin
remote "head -c 262144 /dev/urandom >> $REMOTE_BASE/ap1/f.bin"
stats_out=$("$BIN" -a --append --stats "$RUSER@$HOST:$REMOTE_BASE/ap1/" /tmp/gosync_e2e_local_$$/ap1/ 2>&1) \
  && ok "AP-1 pull --append 退出成功" || bad "AP-1 pull --append 退出失败"
lit=$(literal_of "$stats_out")
# 尾部字面数据 = 786432(远端总长) - 262144(本地前缀) = 524288
if [ -n "$lit" ] && [ "$lit" -eq 524288 ]; then
  ok "AP-1 只传尾部（Literal=${lit} = 总长-前缀）"
else
  bad "AP-1 疑似全量传输（Literal=${lit}，应为 524288）"
fi
rmd5=$(remote "md5sum $REMOTE_BASE/ap1/f.bin | awk '{print \$1}'")
[ "$rmd5" = "$(md5_of /tmp/gosync_e2e_local_$$/ap1/f.bin)" ] \
  && ok "AP-1 内容正确（前缀保留 + 尾部追加）" || bad "AP-1 内容不符"

log "AP-2: push --append（sender 只发尾部字面数据）"
remote "rm -rf $REMOTE_BASE/ap2 && mkdir -p $REMOTE_BASE/ap2"
rm -rf /tmp/gosync_e2e_local_$$/ap2src && mkdir -p /tmp/gosync_e2e_local_$$/ap2src
head -c 524288 /dev/urandom > /tmp/gosync_e2e_local_$$/ap2src/f.bin
"$BIN" -a /tmp/gosync_e2e_local_$$/ap2src/ "$RUSER@$HOST:$REMOTE_BASE/ap2/" >/dev/null 2>&1 \
  && ok "AP-2 首次 push 完成" || bad "AP-2 首次 push 失败"
remote "truncate -s 262144 $REMOTE_BASE/ap2/f.bin"
head -c 262144 /dev/urandom >> /tmp/gosync_e2e_local_$$/ap2src/f.bin
"$BIN" -a --append /tmp/gosync_e2e_local_$$/ap2src/ "$RUSER@$HOST:$REMOTE_BASE/ap2/" >/dev/null 2>&1 \
  && ok "AP-2 push --append 退出成功" || bad "AP-2 push --append 退出失败"
rmd5=$(remote "md5sum $REMOTE_BASE/ap2/f.bin | awk '{print \$1}'")
[ "$rmd5" = "$(md5_of /tmp/gosync_e2e_local_$$/ap2src/f.bin)" ] \
  && ok "AP-2 远端内容正确（尾部追加落地）" || bad "AP-2 远端内容不符"

log "AP-3: pull --append-verify（前缀完好时正常追加）"
remote "rm -rf $REMOTE_BASE/ap3 && mkdir -p $REMOTE_BASE/ap3 && head -c 524288 /dev/urandom > $REMOTE_BASE/ap3/f.bin"
rm -rf /tmp/gosync_e2e_local_$$/ap3 && mkdir -p /tmp/gosync_e2e_local_$$/ap3
"$BIN" -a "$RUSER@$HOST:$REMOTE_BASE/ap3/" /tmp/gosync_e2e_local_$$/ap3/ >/dev/null 2>&1
head -c 262144 /tmp/gosync_e2e_local_$$/ap3/f.bin > /tmp/gosync_e2e_local_$$/ap3/f.tmp && mv /tmp/gosync_e2e_local_$$/ap3/f.tmp /tmp/gosync_e2e_local_$$/ap3/f.bin
remote "head -c 262144 /dev/urandom >> $REMOTE_BASE/ap3/f.bin"
"$BIN" -a --append-verify "$RUSER@$HOST:$REMOTE_BASE/ap3/" /tmp/gosync_e2e_local_$$/ap3/ >/dev/null 2>&1 \
  && ok "AP-3 pull --append-verify 退出成功" || bad "AP-3 pull --append-verify 退出失败"
rmd5=$(remote "md5sum $REMOTE_BASE/ap3/f.bin | awk '{print \$1}'")
[ "$rmd5" = "$(md5_of /tmp/gosync_e2e_local_$$/ap3/f.bin)" ] \
  && ok "AP-3 内容正确" || bad "AP-3 内容不符"

log "AP-4: pull --append-verify（前缀损坏 → 校验失败回退全量重传）"
# 构造损坏的"更短前缀"：截断回 262144 再改坏 1 字节。
# （若文件与源等长，append 语义会直接 skip——generator.c:1845，不进入 verify）
head -c 262144 /tmp/gosync_e2e_local_$$/ap3/f.bin > /tmp/gosync_e2e_local_$$/ap3/f.tmp && mv /tmp/gosync_e2e_local_$$/ap3/f.tmp /tmp/gosync_e2e_local_$$/ap3/f.bin
printf 'X' | dd of=/tmp/gosync_e2e_local_$$/ap3/f.bin bs=1 seek=100 conv=notrunc 2>/dev/null
ap4_out=$("$BIN" -a --append-verify "$RUSER@$HOST:$REMOTE_BASE/ap3/" /tmp/gosync_e2e_local_$$/ap3/ 2>&1) \
  && ok "AP-4 回退全量后退出成功" || bad "AP-4 回退全量退出失败"
printf '%s\n' "$ap4_out" | grep -qi "append verify failed" \
  && ok "AP-4 打印 verify 失败告警" || bad "AP-4 未打印 verify 失败告警"
rmd5=$(remote "md5sum $REMOTE_BASE/ap3/f.bin | awk '{print \$1}'")
[ "$rmd5" = "$(md5_of /tmp/gosync_e2e_local_$$/ap3/f.bin)" ] \
  && ok "AP-4 回退全量后内容正确（损坏前缀被修复）" || bad "AP-4 内容不符（回退失败）"

log "AP-5: pull --append（目标不小于源 → 跳过不传输）"
mt0=$(mtime_of /tmp/gosync_e2e_local_$$/ap3/f.bin)
"$BIN" -a --append "$RUSER@$HOST:$REMOTE_BASE/ap3/" /tmp/gosync_e2e_local_$$/ap3/ >/dev/null 2>&1 \
  && ok "AP-5 pull --append 退出成功" || bad "AP-5 pull --append 退出失败"
mt1=$(mtime_of /tmp/gosync_e2e_local_$$/ap3/f.bin)
[ "$mt0" = "$mt1" ] \
  && ok "AP-5 目标不小于源时跳过（mtime 未变）" || bad "AP-5 未跳过（mtime 已变）"

# -----------------------------------------------------------------------------
# 单文件 push（v0.9.1）：filepath.Walk 的 relPath=="." 曾被当作顶层目录跳过，
# 导致 file list 为空（Files scanned: 0，文件不传输）。
# -----------------------------------------------------------------------------
log "SF-1: 单文件 push -> 目录（Files scanned=1 + 内容正确）"
remote "rm -rf $REMOTE_BASE/sf1 && mkdir -p $REMOTE_BASE/sf1"
printf 'single file push payload' > /tmp/gosync_e2e_local_$$/sf1src.txt
sf1_out=$("$BIN" -a /tmp/gosync_e2e_local_$$/sf1src.txt "$RUSER@$HOST:$REMOTE_BASE/sf1/" 2>&1)
sf1_rc=$?
[ "$sf1_rc" -eq 0 ] \
  && ok "SF-1 单文件 push 退出成功" || bad "SF-1 单文件 push 退出失败（rc=$sf1_rc）"
scanned=$(printf '%s\n' "$sf1_out" | sed -n 's/^  Files scanned: \([0-9]*\).*/\1/p')
[ "$scanned" = "1" ] \
  && ok "SF-1 Files scanned=1" || bad "SF-1 Files scanned=${scanned:-空}（应为 1）"
[ "$(remote "cat $REMOTE_BASE/sf1/sf1src.txt")" = "single file push payload" ] \
  && ok "SF-1 远端内容正确" || bad "SF-1 远端内容不符"

log "SF-2: 单文件 push -> 具体文件名（file_total==1，不误发 '.' 条目）"
remote "rm -rf $REMOTE_BASE/sf2 && mkdir -p $REMOTE_BASE/sf2 && printf old > $REMOTE_BASE/sf2/renamed.txt"
printf 'renamed payload' > /tmp/gosync_e2e_local_$$/sf2src.txt
"$BIN" -a /tmp/gosync_e2e_local_$$/sf2src.txt "$RUSER@$HOST:$REMOTE_BASE/sf2/renamed.txt" >/dev/null 2>&1 \
  && ok "SF-2 push 到具体文件名退出成功" || bad "SF-2 push 到具体文件名退出失败"
[ "$(remote "cat $REMOTE_BASE/sf2/renamed.txt")" = "renamed payload" ] \
  && ok "SF-2 目标文件被正确覆盖" || bad "SF-2 目标文件未被覆盖"

log "SF-3: 单文件 push --bwlimit（v0.9 最初失败场景回归）"
remote "rm -rf $REMOTE_BASE/sf3 && mkdir -p $REMOTE_BASE/sf3"
head -c 131072 /dev/urandom > /tmp/gosync_e2e_local_$$/sf3src.bin
"$BIN" -a --bwlimit=512 /tmp/gosync_e2e_local_$$/sf3src.bin "$RUSER@$HOST:$REMOTE_BASE/sf3/" >/dev/null 2>&1 \
  && ok "SF-3 单文件 --bwlimit push 退出成功" || bad "SF-3 单文件 --bwlimit push 退出失败"
[ "$(remote "md5sum $REMOTE_BASE/sf3/sf3src.bin | awk '{print \$1}'")" = "$(md5_of /tmp/gosync_e2e_local_$$/sf3src.bin)" ] \
  && ok "SF-3 内容正确" || bad "SF-3 内容不符"

log "SF-4: 单文件 push --inplace -> 具体文件名（inode 保持）"
remote "rm -rf $REMOTE_BASE/sf4 && mkdir -p $REMOTE_BASE/sf4 && printf old > $REMOTE_BASE/sf4/f.txt"
ino0=$(remote "stat -c %i $REMOTE_BASE/sf4/f.txt")
printf 'inplace payload' > /tmp/gosync_e2e_local_$$/sf4src.txt
"$BIN" -a --inplace /tmp/gosync_e2e_local_$$/sf4src.txt "$RUSER@$HOST:$REMOTE_BASE/sf4/f.txt" >/dev/null 2>&1 \
  && ok "SF-4 单文件 --inplace 退出成功" || bad "SF-4 单文件 --inplace 退出失败"
ino1=$(remote "stat -c %i $REMOTE_BASE/sf4/f.txt")
[ "$ino0" = "$ino1" ] \
  && ok "SF-4 inode 保持（${ino0}）" || bad "SF-4 inode 变化（${ino0} -> ${ino1}）"
[ "$(remote "cat $REMOTE_BASE/sf4/f.txt")" = "inplace payload" ] \
  && ok "SF-4 内容正确" || bad "SF-4 内容不符"

log "SF-5: 单文件 symlink push -> 目录（不跟随链接，远端落地 symlink）"
printf 'symlink target payload' > /tmp/gosync_e2e_local_$$/sf5target.txt
ln -sfn /tmp/gosync_e2e_local_$$/sf5target.txt /tmp/gosync_e2e_local_$$/sf5link
remote "rm -rf $REMOTE_BASE/sf5 && mkdir -p $REMOTE_BASE/sf5"
"$BIN" -a /tmp/gosync_e2e_local_$$/sf5link "$RUSER@$HOST:$REMOTE_BASE/sf5/" >/dev/null 2>&1 \
  && ok "SF-5 symlink push 退出成功" || bad "SF-5 symlink push 退出失败"
[ "$(remote "test -L $REMOTE_BASE/sf5/sf5link && echo yes")" = "yes" ] \
  && ok "SF-5 远端是符号链接（非普通文件）" || bad "SF-5 远端不是符号链接"
[ "$(remote "readlink $REMOTE_BASE/sf5/sf5link")" = "/tmp/gosync_e2e_local_$$/sf5target.txt" ] \
  && ok "SF-5 链接目标正确（未跟随）" || bad "SF-5 链接目标不符"
[ "$(remote "cat $REMOTE_BASE/sf5target.txt 2>/dev/null || echo absent")" = "absent" ] \
  && ok "SF-5 未误传目标内容" || bad "SF-5 误传了目标文件内容"

log "SF-6: 单文件 symlink push -> 具体文件名（file_total==1 语义）"
remote "rm -rf $REMOTE_BASE/sf6 && mkdir -p $REMOTE_BASE/sf6"
"$BIN" -a /tmp/gosync_e2e_local_$$/sf5link "$RUSER@$HOST:$REMOTE_BASE/sf6/renamed_link" >/dev/null 2>&1 \
  && ok "SF-6 symlink push 到具体文件名退出成功" || bad "SF-6 symlink push 到具体文件名退出失败"
[ "$(remote "test -L $REMOTE_BASE/sf6/renamed_link && echo yes")" = "yes" ] \
  && ok "SF-6 远端 renamed_link 是符号链接" || bad "SF-6 远端 renamed_link 不是符号链接"
[ "$(remote "readlink $REMOTE_BASE/sf6/renamed_link")" = "/tmp/gosync_e2e_local_$$/sf5target.txt" ] \
  && ok "SF-6 链接目标正确" || bad "SF-6 链接目标不符"

# =============================================================================
echo ""
log "===== 结果: PASS=$PASS FAIL=$FAIL ====="
if [ "$FAIL" -gt 0 ]; then
  printf '  失败用例:\n'; printf '    - %s\n' "${FAILED_CASES[@]}"
  exit 1
fi
exit 0
